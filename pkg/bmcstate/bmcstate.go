// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package bmcstate is the state of the BMC itself: whether it is starting,
// ready, degraded by an open problem, updating or on its way down. The state
// of the host is in hostpower.
package bmcstate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"src.kyanite.computer/core/fsm"
	"src.kyanite.computer/core/telemetry/keys"
)

const (
	defaultStartTimeout = 2 * time.Minute
	defaultQuiesce      = 10 * time.Second
	component           = "bmc"
)

var (
	// ErrConfig reports an unusable [Config].
	ErrConfig = errors.New("bmcstate: invalid config")
	// ErrUpdating refuses a restart or an update while an image is written.
	ErrUpdating = errors.New("a firmware update is running")
	// ErrRestarting refuses everything on the way down.
	ErrRestarting = errors.New("the BMC is restarting")
)

// State is what the BMC is doing.
type State uint8

const (
	// Starting is until every part has reported, or the time for it is over.
	Starting State = iota
	// Ready is without an open problem.
	Ready
	// Degraded is with at least one open problem.
	Degraded
	// Updating is while an image is written.
	Updating
	// Restarting is the way down. Nothing new is accepted.
	Restarting
)

// String returns the state in lower case.
func (s State) String() string {
	switch s {
	case Starting:
		return "starting"
	case Ready:
		return "ready"
	case Degraded:
		return "degraded"
	case Updating:
		return "updating"
	case Restarting:
		return "restarting"
	}
	return "unknown"
}

// Problem keeps the BMC from being ready. There is one per part at most.
type Problem struct {
	// Part is the part of the BMC, such as "store".
	Part string
	// Text is for people.
	Text     string
	Critical bool
}

// Reason is why the BMC restarts, for the log.
type Reason struct {
	Text string
	// Actor is the account that asked for it, or "console". It is empty if
	// the BMC restarts by itself.
	Actor string
}

// Status is a snapshot.
type Status struct {
	State State
	Since time.Time
	// Problems are in the order of their parts. They are told in every state.
	Problems []Problem
}

// Config configures a [Machine].
type Config struct {
	// Parts are the names of what is started. Each has to report with
	// [Machine.Up] or [Machine.Raise].
	Parts []string
	// StartTimeout is how long they have. The ones that are missing then
	// become problems.
	StartTimeout time.Duration
	// Quiesce are called before a restart, one after another: the button of
	// the host first, then the store. One that fails is logged and does not
	// stop the restart.
	Quiesce []func(context.Context) error
	// QuiesceTimeout bounds all of them together, and then the BMC restarts
	// even if one is not done. It has to be longer than the longest press of a
	// button of the host, see the timing of hostpower.
	QuiesceTimeout time.Duration
	// Reset restarts the BMC. It does not return on a device.
	Reset func(Reason)
	// Changed is told about every new status, in their order. It must neither
	// block nor call the machine.
	Changed func(Status)
	// Log receives the changes. The default is the default logger.
	Log *slog.Logger
}

// DefaultConfig returns the default times. Reset has to be set.
func DefaultConfig() Config {
	return Config{StartTimeout: defaultStartTimeout, QuiesceTimeout: defaultQuiesce}
}

// Normalize fills defaults and reports whether the configuration is usable.
func (c *Config) Normalize() error {
	if c.Reset == nil {
		return fmt.Errorf("%w: no reset", ErrConfig)
	}
	if c.StartTimeout <= 0 {
		c.StartTimeout = defaultStartTimeout
	}
	if c.QuiesceTimeout <= 0 {
		c.QuiesceTimeout = defaultQuiesce
	}
	if c.Changed == nil {
		c.Changed = func(Status) {}
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	return nil
}

type trigger uint8

const (
	evaluate trigger = iota // the parts or the problems changed
	update
	updated
	restart
)

// Machine is the state machine of the BMC. Its methods may be called from any
// goroutine.
type Machine struct {
	cfg     Config
	restart chan Reason

	mu       sync.Mutex // guards the rest, and so owns sm
	sm       *fsm.Instance[State, trigger, struct{}]
	since    time.Time
	missing  map[string]bool // the parts that have not reported
	problems map[string]Problem
}

// New returns a machine that is starting, or ready if it has no parts to wait
// for. It already calls cfg.Changed then.
func New(cfg Config) (*Machine, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	m := &Machine{
		cfg: cfg, restart: make(chan Reason, 1), since: time.Now(),
		missing: make(map[string]bool), problems: make(map[string]Problem),
	}
	for _, p := range cfg.Parts {
		m.missing[p] = true
	}
	table, err := m.table()
	if err != nil {
		return nil, err
	}
	m.sm = table.Instance()
	if len(m.missing) == 0 {
		_ = m.fire(evaluate) // every state takes it
	}
	return m, nil
}

func (m *Machine) table() (*fsm.Config[State, trigger, struct{}], error) {
	guard := func(name string, fn func() bool) fsm.Guard[struct{}] {
		return fsm.Guard[struct{}]{Name: name, Fn: func(context.Context, struct{}) bool { return fn() }}
	}
	starting := guard("starting", func() bool { return len(m.missing) > 0 })
	started := guard("started", func() bool { return len(m.missing) == 0 })
	open := guard("open problem", func() bool { return len(m.problems) > 0 })
	degraded := guard("started with a problem", func() bool { return len(m.missing) == 0 && len(m.problems) > 0 })
	solved := guard("no problem", func() bool { return len(m.problems) == 0 })

	b := fsm.New[State, trigger, struct{}](Starting).Observe(m.moved)
	b.State(Starting).
		Permit(evaluate, Degraded, degraded).Permit(evaluate, Ready, started).Ignore(evaluate).
		Permit(update, Updating).Permit(restart, Restarting)
	b.State(Ready).
		Permit(evaluate, Degraded, open).Ignore(evaluate).
		Permit(update, Updating).Permit(restart, Restarting)
	b.State(Degraded).
		Permit(evaluate, Ready, solved).Ignore(evaluate).
		Permit(update, Updating).Permit(restart, Restarting)
	b.State(Updating).
		Ignore(evaluate).
		Permit(updated, Starting, starting).Permit(updated, Degraded, open).Permit(updated, Ready)
	b.State(Restarting).
		Ignore(evaluate)
	return b.Build()
}

// moved runs under the mutex.
func (m *Machine) moved(ctx context.Context, tr fsm.Transition[State, trigger], _ struct{}) {
	m.since = time.Now()
	level, msg := slog.LevelInfo, "BMC is "+tr.Destination.String()
	if tr.Destination == Degraded {
		level = slog.LevelWarn
		var parts []string
		for _, p := range m.status().Problems {
			parts = append(parts, p.Part)
		}
		msg += ": " + strings.Join(parts, ", ")
	}
	m.log(ctx, level, msg)
}

func (m *Machine) log(ctx context.Context, level slog.Level, msg string) {
	m.cfg.Log.LogAttrs(ctx, level, msg, slog.String(keys.Component, component))
}

// fire runs a trigger and publishes the status. The caller holds the mutex.
func (m *Machine) fire(t trigger) error {
	err := m.sm.Fire(context.Background(), t, struct{}{})
	if err == nil {
		m.cfg.Changed(m.status())
	}
	return err
}

func (m *Machine) status() Status {
	s := Status{State: m.sm.State(), Since: m.since}
	for _, p := range m.problems {
		s.Problems = append(s.Problems, p)
	}
	slices.SortFunc(s.Problems, func(a, b Problem) int { return strings.Compare(a.Part, b.Part) })
	return s
}

// Status returns the state and the open problems.
func (m *Machine) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status()
}

// Up reports that a part has started. A problem it raised before stays open.
func (m *Machine) Up(part string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.missing[part] {
		delete(m.missing, part)
		_ = m.fire(evaluate) // every state takes it
	}
}

// Raise opens a problem, or replaces the one that the part has. It counts as
// the report of a part that is starting.
func (m *Machine) Raise(p Problem) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.raise(p)
}

func (m *Machine) raise(p Problem) {
	was, open := m.problems[p.Part]
	if open && was == p && !m.missing[p.Part] {
		return
	}
	delete(m.missing, p.Part)
	m.problems[p.Part] = p
	level := slog.LevelWarn
	if p.Critical {
		level = slog.LevelError
	}
	m.log(context.Background(), level, p.Part+": "+p.Text)
	_ = m.fire(evaluate) // every state takes it
}

// Clear closes the problem of a part, if it has one.
func (m *Machine) Clear(part string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, open := m.problems[part]; !open {
		return
	}
	delete(m.problems, part)
	m.log(context.Background(), slog.LevelInfo, part+": solved")
	_ = m.fire(evaluate) // every state takes it
}

// refusal is why nothing new is accepted now, and nil if it is. The caller
// holds the mutex.
func (m *Machine) refusal() error {
	switch m.sm.State() {
	case Updating:
		return ErrUpdating
	case Restarting:
		return ErrRestarting
	}
	return nil
}

// Update begins a firmware update, unless one is running or the BMC restarts.
// The caller has to call done once, with how it ended.
func (m *Machine) Update() (done func(error), err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.refusal(); err != nil {
		return nil, err
	}
	if err := m.fire(update); err != nil {
		return nil, err
	}
	var once sync.Once
	return func(result error) {
		once.Do(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			level, msg := slog.LevelInfo, "firmware update done"
			if result != nil {
				level, msg = slog.LevelError, fmt.Sprintf("firmware update failed: %v", result)
			}
			m.log(context.Background(), level, msg)
			_ = m.fire(updated) // only Restart could leave the state, and it was refused
		})
	}, nil
}

// Restart asks for a restart of the BMC, which [Machine.Run] carries out. It
// is refused during an update. A crash and the watchdog do not ask.
func (m *Machine) Restart(r Reason) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.refusal(); err != nil {
		return err
	}
	if err := m.fire(restart); err != nil {
		return err
	}
	m.restart <- r // The state changes only once, so there is room.
	return nil
}

// Run watches the time for the start and carries out a restart. On a device it
// does not return from that. A restart that was accepted is carried out even if
// ctx ends.
func (m *Machine) Run(ctx context.Context) error {
	late := time.NewTimer(m.cfg.StartTimeout)
	defer late.Stop()
	for {
		select {
		case <-ctx.Done():
			select {
			case r := <-m.restart:
				m.goDown(ctx, r)
				return nil
			default:
				return ctx.Err()
			}
		case <-late.C:
			m.startOver()
		case r := <-m.restart:
			m.goDown(ctx, r)
			return nil
		}
	}
}

// startOver ends the start: what is missing by now is a problem.
func (m *Machine) startOver() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, part := range m.cfg.Parts {
		if m.missing[part] {
			m.raise(Problem{Part: part, Text: fmt.Sprintf("did not start within %v", m.cfg.StartTimeout)})
		}
	}
}

func (m *Machine) goDown(ctx context.Context, r Reason) {
	msg := "the BMC restarts: " + r.Text
	if r.Actor != "" {
		msg += " (" + r.Actor + ")"
	}
	m.log(ctx, slog.LevelWarn, msg)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.cfg.QuiesceTimeout)
	defer cancel()
	for _, quiesce := range m.cfg.Quiesce {
		if err := quiesce(ctx); err != nil {
			m.log(ctx, slog.LevelError, fmt.Sprintf("before the restart: %v", err))
		}
	}
	m.cfg.Reset(r)
}
