// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package hostconsole owns the serial console of the host. It keeps the last
// output, and decides who types.
//
// Anybody may watch. The first session that wants to type does, until it ends,
// and the next one that asks follows. Meanwhile the connector on the board has no
// input. It always has the output.
//
// Package consolebus brings it to those who watch and type.
//
// What the host prints is not to be trusted. It belongs on a terminal and never
// into the log of the BMC.
package hostconsole

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"src.kyanite.computer/cairn/pkg/consolebus"
	"src.kyanite.computer/core/telemetry/keys"
)

const (
	component = "hostconsole"

	// defaultKeep fits into one message of the bus, which has up to 256 KiB.
	defaultKeep     = 240 << 10
	defaultLease    = 30 * time.Second
	defaultSessions = 8
)

// ErrConfig reports an unusable [Config].
var ErrConfig = errors.New("hostconsole: invalid config")

// Driver is the line to the host.
type Driver interface {
	// Write sends to the host.
	Write(b []byte) (int, error)
	// TakeInput makes the host listen to Write and no longer to the connector,
	// or the other way round. The latter is how a driver starts.
	TakeInput(take bool) error
}

// Config configures a [Console].
type Config struct {
	// Open opens the line. The driver passes on what the host prints to received.
	// lost says that characters are missing right after it.
	Open func(received func(data []byte, lost bool)) (Driver, error)
	// Keep is how many bytes of output are kept.
	Keep int
	// Lease is how long a session lasts that does not renew itself.
	Lease time.Duration
	// Sessions bounds the sessions.
	Sessions int
	// Log receives who types. The default is the default logger.
	Log *slog.Logger
}

// Normalize fills defaults and reports whether the configuration is usable.
func (c *Config) Normalize() error {
	if c.Open == nil {
		return fmt.Errorf("%w: no line to the host", ErrConfig)
	}
	if c.Keep <= 0 {
		c.Keep = defaultKeep
	}
	if c.Lease <= 0 {
		c.Lease = defaultLease
	}
	if c.Sessions <= 0 {
		c.Sessions = defaultSessions
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	return nil
}

type session struct {
	who     consolebus.Who
	watches bool
	until   time.Time
}

// Console is the console of the host. It is safe for concurrent use.
type Console struct {
	cfg    Config
	driver Driver
	fresh  chan struct{} // holds a value if there is output to take

	// out guards the output. The driver adds to it from an interrupt service.
	out    sync.Mutex
	ring   []byte
	end    uint64 // how much the host printed
	taken  uint64 // what [Console.Take] returned
	losses int    // since then

	// mu guards the sessions, and is held while the line changes its input.
	mu       sync.Mutex
	sessions map[string]*session
	writer   string // the ID of the session that types, empty for none
	closed   bool
}

// New opens the line to the host.
func New(cfg Config) (*Console, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	c := &Console{cfg: cfg, ring: make([]byte, cfg.Keep), fresh: make(chan struct{}, 1), sessions: make(map[string]*session)}
	var err error
	if c.driver, err = cfg.Open(c.received); err != nil {
		return nil, err
	}
	return c, nil
}

// received takes output from the driver.
func (c *Console) received(data []byte, lost bool) {
	c.out.Lock()
	c.keep(data)
	if lost {
		c.losses++
		c.keep([]byte(consolebus.LostText))
	}
	c.out.Unlock()
	select {
	case c.fresh <- struct{}{}:
	default:
	}
}

func (c *Console) keep(data []byte) {
	for len(data) > 0 {
		n := copy(c.ring[c.end%uint64(len(c.ring)):], data)
		data = data[n:]
		c.end += uint64(n)
	}
}

// Fresh returns a channel with a value when there is output that [Console.Take]
// did not return yet.
func (c *Console) Fresh() <-chan struct{} { return c.fresh }

// Take returns the next output, up to limit bytes, and false if there is none. It
// is for the one who tells the others.
func (c *Console) Take(limit int) (consolebus.Chunk, bool) {
	c.out.Lock()
	defer c.out.Unlock()
	if kept := uint64(len(c.ring)); c.end-c.taken > kept {
		c.taken = c.end - kept
	}
	to := min(c.end, c.taken+uint64(limit))
	k := consolebus.Chunk{Offset: c.taken, Data: c.copyOut(c.taken, to), Losses: c.losses}
	c.taken, c.losses = to, 0
	return k, len(k.Data) > 0
}

// Last returns the end of the output, up to limit bytes.
func (c *Console) Last(limit int) consolebus.Chunk {
	c.out.Lock()
	defer c.out.Unlock()
	from := c.end - min(c.end, uint64(len(c.ring)), uint64(limit))
	return consolebus.Chunk{Offset: from, Data: c.copyOut(from, c.end)}
}

func (c *Console) copyOut(from, to uint64) []byte {
	b := make([]byte, 0, to-from)
	for from < to {
		at := from % uint64(len(c.ring))
		part := c.ring[at:min(uint64(len(c.ring)), at+to-from)]
		b = append(b, part...)
		from += uint64(len(part))
	}
	return b
}

// Attach opens a session for who, or renews the one with the given ID. One that
// does not only watch becomes the one that types if nobody else does.
func (c *Console) Attach(id string, who consolebus.Who, watches bool) (consolebus.Session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return consolebus.Session{}, consolebus.ErrClosed
	}
	c.expire()
	s := c.sessions[id]
	switch {
	case id != "" && s == nil:
		return consolebus.Session{}, consolebus.ErrNoSession
	case s == nil && who.Account == "":
		return consolebus.Session{}, errors.New("hostconsole: a session without an account")
	case s == nil && len(c.sessions) >= c.cfg.Sessions:
		return consolebus.Session{}, consolebus.ErrFull
	case s == nil:
		id, s = rand.Text(), &session{who: who, watches: watches}
		c.sessions[id] = s
	}
	s.until = time.Now().Add(c.cfg.Lease)
	if c.writer == "" && !s.watches {
		if err := c.driver.TakeInput(true); err != nil {
			delete(c.sessions, id)
			return consolebus.Session{}, errors.Join(err, c.driver.TakeInput(false))
		}
		c.writer = id
		c.log(slog.LevelInfo, s.who.Account+" types on the console of the host ("+s.who.Source+")")
	}
	state := consolebus.Session{ID: id, Types: c.writer == id, Lease: c.cfg.Lease}
	if w := c.sessions[c.writer]; w != nil {
		state.Writer = &consolebus.Who{Account: w.who.Account, Source: w.who.Source}
	}
	return state, nil
}

// Detach ends a session.
func (c *Console) Detach(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessions[id] == nil {
		return consolebus.ErrNoSession
	}
	c.finish(id)
	return nil
}

// Type sends what a session types to the host.
func (c *Console) Type(id string, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expire()
	switch {
	case c.sessions[id] == nil:
		return consolebus.ErrNoSession
	case c.writer != id:
		return consolebus.ErrNotWriter
	}
	_, err := c.driver.Write(data)
	return err
}

// Run ends the sessions that do not renew themselves until ctx ends.
func (c *Console) Run(ctx context.Context) error {
	t := time.NewTicker(c.cfg.Lease / 10)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			c.mu.Lock()
			c.expire()
			c.mu.Unlock()
		}
	}
}

// Close ends all sessions and gives the input back to the connector, for a
// restart. There are no new ones afterwards.
func (c *Console) Close(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for id := range c.sessions {
		c.finish(id)
	}
	return nil
}

func (c *Console) expire() {
	now := time.Now()
	for id, s := range c.sessions {
		if now.After(s.until) {
			c.finish(id)
		}
	}
}

// finish ends a session.
func (c *Console) finish(id string) {
	s := c.sessions[id]
	delete(c.sessions, id)
	if c.writer != id {
		return
	}
	c.writer = ""
	c.log(slog.LevelInfo, s.who.Account+" no longer types on the console of the host ("+s.who.Source+")")
	if err := c.driver.TakeInput(false); err != nil {
		c.log(slog.LevelError, fmt.Sprintf("the serial connector of the host has no input: %v", err))
	}
}

func (c *Console) log(level slog.Level, msg string) {
	c.cfg.Log.LogAttrs(context.Background(), level, msg, slog.String(keys.Component, component))
}
