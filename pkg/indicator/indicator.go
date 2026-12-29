// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package indicator owns the LEDs of the enclosure, and the button that finds the
// machine in the rack.
//
// The heartbeat blinks as long as the BMC works, the power LED tells that the
// host is on, and the fault LED is lit for a warning and blinks for something
// critical. The location LED is up to people: they switch it with its button,
// Redfish or the console.
package indicator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"src.kyanite.computer/core/telemetry/keys"
)

const (
	component    = "indicator"
	defaultPoll  = 50 * time.Millisecond
	defaultBlink = 500 * time.Millisecond
	// defaultStill is how long the pulse may stand still.
	defaultStill = 5 * time.Second
	// quiet is how long everything has to work before a failure is logged
	// again.
	quiet = time.Minute
	// fromButton is who switches the location LED with its button.
	fromButton = "the button"
)

// ErrConfig reports an unusable [Config].
var ErrConfig = errors.New("indicator: invalid config")

// LED is one of the LEDs.
type LED uint8

// The LEDs.
const (
	Heartbeat LED = iota + 1
	Location
	Power
	Fault
)

// Driver is the LEDs and the button of a board.
type Driver interface {
	// Set lights an LED. It does nothing if the board does not have it.
	Set(led LED, lit bool) error
	// Held reports whether somebody presses the location button. It is false
	// on a board without one.
	Held() (bool, error)
}

// Level is how bad something is.
type Level uint8

// The levels.
const (
	Good Level = iota
	Warning
	Critical
)

// State is what the LEDs show, except for the location.
type State struct {
	HostOn bool
	Worst  Level
}

// Config configures a [Service].
type Config struct {
	Driver Driver
	// State returns what to show.
	State func() State
	// Pulse counts up as long as the BMC works. Without it the heartbeat only
	// tells that the service runs.
	Pulse func() uint64
	// Changed is told whether the location LED is lit. It must neither block
	// nor call the service.
	Changed func(location bool)
	// Poll is the time between two looks at everything. The button has to be
	// pressed for two of them.
	Poll time.Duration
	// Blink is how long a blinking LED is lit and dark.
	Blink time.Duration
	// Still is how long Pulse may stand still before the heartbeat stops.
	Still time.Duration
	// Log receives the changes. The default is the default logger.
	Log *slog.Logger
}

// Normalize fills defaults and reports whether the configuration is usable.
func (c *Config) Normalize() error {
	if c.Driver == nil || c.State == nil {
		return fmt.Errorf("%w: it needs a driver and a state", ErrConfig)
	}
	if c.Changed == nil {
		c.Changed = func(bool) {}
	}
	if c.Poll <= 0 {
		c.Poll = defaultPoll
	}
	if c.Blink <= 0 {
		c.Blink = defaultBlink
	}
	if c.Still <= 0 {
		c.Still = defaultStill
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	return nil
}

// Service shows the state.
type Service struct {
	cfg Config

	mu       sync.Mutex
	location bool

	// The rest belongs to the goroutine of Run.
	lit        map[LED]bool // what the driver has taken
	begin      time.Time
	pulse      uint64
	moved      time.Time // when the pulse last did
	held, down bool      // the button at the last look, and for two of them
	failed     time.Time // when something last did not work, to log it once
}

// New returns a service. It touches nothing.
func New(cfg Config) (*Service, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return &Service{cfg: cfg}, nil
}

// SetLocation lights the location LED or turns it off. actor and source say in
// the log who wanted that.
func (s *Service) SetLocation(on bool, actor, source string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setLocation(on, actor, source)
}

func (s *Service) setLocation(on bool, actor, source string) {
	if s.location == on {
		return
	}
	s.location = on
	s.cfg.Changed(on)
	what := "off"
	if on {
		what = "on"
	}
	who := actor
	if source != "" {
		who += ", " + source
	}
	s.cfg.Log.LogAttrs(context.Background(), slog.LevelInfo, fmt.Sprintf("the location LED is %s (%s)", what, who),
		slog.String(keys.Component, component), slog.String("actor", actor), slog.String("source", source))
}

// Location reports whether the location LED is meant to be lit.
func (s *Service) Location() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.location
}

// Run shows the state until ctx ends. The LEDs then stay as they are.
func (s *Service) Run(ctx context.Context) error {
	s.lit, s.begin, s.moved = make(map[LED]bool), time.Now(), time.Now()
	s.held, s.down = true, true // A button that is held from the start does nothing.
	t := time.NewTicker(s.cfg.Poll)
	defer t.Stop()
	for {
		s.round(ctx)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

func (s *Service) round(ctx context.Context) {
	errs := []error{s.look()}
	now := s.cfg.State()
	blink := time.Since(s.begin)/s.cfg.Blink%2 == 0
	if s.alive() {
		errs = append(errs, s.set(Heartbeat, blink))
	}
	errs = append(errs,
		s.set(Location, s.Location()),
		s.set(Power, now.HostOn),
		s.set(Fault, now.Worst == Warning || now.Worst == Critical && blink))

	err := errors.Join(errs...)
	if err == nil {
		return
	}
	if s.failed.IsZero() || time.Since(s.failed) > quiet {
		s.cfg.Log.LogAttrs(ctx, slog.LevelWarn, "the LEDs do not work: "+err.Error(), slog.String(keys.Component, component))
	}
	s.failed = time.Now()
}

// look toggles the location LED when its button goes down.
func (s *Service) look() error {
	held, err := s.cfg.Driver.Held()
	if err != nil {
		return fmt.Errorf("read the button: %w", err)
	}
	if held && s.held && !s.down {
		s.mu.Lock()
		s.setLocation(!s.location, fromButton, "")
		s.mu.Unlock()
		s.down = true
	}
	s.held, s.down = held, s.down && held
	return nil
}

func (s *Service) alive() bool {
	if s.cfg.Pulse == nil {
		return true
	}
	if p := s.cfg.Pulse(); p != s.pulse {
		s.pulse, s.moved = p, time.Now()
	}
	return time.Since(s.moved) < s.cfg.Still
}

func (s *Service) set(led LED, lit bool) error {
	if was, ok := s.lit[led]; ok && was == lit {
		return nil
	}
	if err := s.cfg.Driver.Set(led, lit); err != nil {
		delete(s.lit, led) // It may show anything now.
		return fmt.Errorf("LED %d: %w", led, err)
	}
	s.lit[led] = lit
	return nil
}
