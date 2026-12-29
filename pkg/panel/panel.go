// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package panel puts the BMC between the buttons of the front panel and the
// host, so that a policy can decide what they do.
//
// The hardware passes the buttons on without the BMC, and that is the safe
// state. A [Service] takes them over once everything that a press needs has
// worked for a while. From then on a press is a request on the internal bus like
// any other. If something fails, the hardware gets the buttons back at once,
// also in the middle of a press.
package panel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/core/telemetry/keys"
)

const (
	component      = "panel"
	defaultSettle  = 10 * time.Second
	defaultPoll    = 20 * time.Millisecond
	defaultTimeout = time.Second
	// startTime is how long nobody has to hear that something is missing.
	startTime = 30 * time.Second

	// How often and how far apart Run tries to give the buttons back when it
	// ends.
	backTries = 20
	backPause = 50 * time.Millisecond
)

var (
	// ErrConfig reports an unusable [Config].
	ErrConfig = errors.New("panel: invalid config")
	// ErrHeld is what [Lines] refuse to be taken over with while somebody
	// holds a button down.
	ErrHeld = errors.New("panel: a button is held down")
)

// Lines are the buttons and their way to the host.
type Lines interface {
	// Held reports whether somebody holds the button of the panel down.
	Held(b bmcdev.Button) (bool, error)
	// TakeOver cuts the buttons off from the host. After an error they are
	// not.
	TakeOver() error
	// PassOn gives them back to the hardware. It can be repeated.
	PassOn() error
}

// Host is where a press goes, such as a busview.View.
type Host interface {
	// RequestPower returns one of the errors of package bmcdev if the press is
	// refused. Any other error means that it was not carried out.
	RequestPower(ctx context.Context, r bmcdev.PowerRequest) error
}

// Config configures a [Service].
type Config struct {
	Lines   Lines
	Buttons []bmcdev.Button
	Host    Host
	// Healthy returns why a press would not reach the host through the BMC.
	Healthy func() error
	// Changed is told whether the BMC handles the buttons. It must neither
	// block nor call the service.
	Changed func(handled bool)
	// Settle is how long everything has to be healthy before the buttons are
	// taken over.
	Settle time.Duration
	// Poll is the time between two looks at the buttons. A press has to be
	// there for two of them.
	Poll time.Duration
	// Timeout is how long the answer to a press may take.
	Timeout time.Duration
	// Log receives the changes. The default is the default logger.
	Log *slog.Logger
}

// Normalize fills defaults and reports whether the configuration is usable.
func (c *Config) Normalize() error {
	if c.Lines == nil || c.Host == nil || c.Healthy == nil || len(c.Buttons) == 0 {
		return fmt.Errorf("%w: it needs lines, buttons, a host and its health", ErrConfig)
	}
	if c.Changed == nil {
		c.Changed = func(bool) {}
	}
	if c.Settle <= 0 {
		c.Settle = defaultSettle
	}
	if c.Poll <= 0 {
		c.Poll = defaultPoll
	}
	if c.Timeout <= 0 {
		c.Timeout = defaultTimeout
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	return nil
}

// actions are what the buttons ask for.
var actions = map[bmcdev.Button]bmcdev.PowerAction{
	bmcdev.PowerButton: bmcdev.ActionPush,
	bmcdev.ResetButton: bmcdev.ActionReset,
	bmcdev.NMIButton:   bmcdev.ActionNMI,
}

// Service handles the buttons.
type Service struct {
	cfg Config

	mu      sync.Mutex
	handled bool
	stopped bool

	// The rest belongs to the goroutine of Run.
	begin time.Time
	since time.Time // when everything was healthy again
	was   map[bmcdev.Button]look
	told  string // the last failure that was logged
}

// look is what is known of a button.
type look struct {
	held bool // at the last poll
	down bool // held for two polls, and asked for
}

// New returns a service. It touches nothing.
func New(cfg Config) (*Service, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return &Service{cfg: cfg}, nil
}

// Run handles the buttons until ctx ends, and then gives them back, also after a
// panic.
func (s *Service) Run(ctx context.Context) error {
	defer func() {
		for range backTries {
			if s.passOn() == nil {
				return
			}
			time.Sleep(backPause)
		}
	}()
	s.begin, s.since, s.was = time.Now(), time.Now(), make(map[bmcdev.Button]look)
	t := time.NewTicker(s.cfg.Poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			if err := s.round(ctx); err != nil {
				s.fail(ctx, err)
			}
		}
	}
}

// Stop gives the buttons back for good, before the BMC restarts.
func (s *Service) Stop(context.Context) error {
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	return s.passOn()
}

func (s *Service) passOn() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.cfg.Lines.PassOn(); err != nil {
		return fmt.Errorf("give the buttons back: %w", err)
	}
	if s.handled {
		s.handled = false
		s.cfg.Changed(false)
	}
	return nil
}

// fail gives the buttons back and starts to wait again.
func (s *Service) fail(ctx context.Context, err error) {
	s.mu.Lock()
	starting := !s.handled && time.Since(s.begin) < startTime
	s.mu.Unlock()
	back := s.passOn()
	s.since = time.Now()
	clear(s.was)
	if starting && back == nil {
		return // The others take a while to start.
	}
	err = errors.Join(err, back)
	if text := err.Error(); text != s.told {
		s.told = text
		s.log(ctx, slog.LevelWarn, "the front panel works without the BMC: "+text)
	}
}

// round looks at everything once. An error ends the handling of the buttons.
func (s *Service) round(ctx context.Context) error {
	if err := s.cfg.Healthy(); err != nil {
		return err
	}
	s.mu.Lock()
	handled, stopped := s.handled, s.stopped
	s.mu.Unlock()
	switch {
	case stopped:
		return nil
	case !handled:
		if time.Since(s.since) < s.cfg.Settle {
			return nil
		}
		return s.takeOver(ctx)
	}
	for _, b := range s.cfg.Buttons {
		if err := s.follow(ctx, b); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) takeOver(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil
	}
	switch err := s.cfg.Lines.TakeOver(); {
	case errors.Is(err, ErrHeld):
		return nil // The next round tries again.
	case err != nil:
		return fmt.Errorf("take the buttons over: %w", err)
	}
	s.handled, s.told = true, ""
	s.cfg.Changed(true)
	s.log(ctx, slog.LevelInfo, "the BMC handles the buttons of the front panel")
	return nil
}

// follow asks for what a button does once it is pressed.
func (s *Service) follow(ctx context.Context, b bmcdev.Button) error {
	held, err := s.cfg.Lines.Held(b)
	if err != nil {
		return fmt.Errorf("read a button: %w", err)
	}
	l := s.was[b]
	press := held && l.held && !l.down
	s.was[b] = look{held: held, down: held && (l.down || press)}
	if !press {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	err = s.cfg.Host.RequestPower(ctx, bmcdev.PowerRequest{Action: actions[b], Actor: bmcdev.SourcePanel, Source: bmcdev.SourcePanel})
	if err == nil || errors.Is(err, bmcdev.ErrPanelLocked) || errors.Is(err, bmcdev.ErrPowerBusy) || errors.Is(err, bmcdev.ErrPowerState) {
		return nil // It was carried out or refused, and the owner of the host has logged it.
	}
	// The finger may still be there, and then the hardware takes it from here.
	return fmt.Errorf("a press did not get through: %w", err)
}

func (s *Service) log(ctx context.Context, level slog.Level, msg string) {
	s.cfg.Log.LogAttrs(ctx, level, msg, slog.String(keys.Component, component))
}
