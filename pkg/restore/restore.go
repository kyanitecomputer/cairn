// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package restore decides whether the host comes back on after the power of the
// whole machine was lost. A restart of the BMC alone never touches the host.
//
// It is a client of the internal bus like any other: a [Service] watches the
// host and asks for it to be switched on.
package restore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/core/telemetry/keys"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

const (
	component = "restore"
	actor     = "the restore policy"

	defaultSettle = 10 * time.Second
	defaultPoll   = time.Second
	defaultRetry  = 5 * time.Second
	// tries is how often the host is asked for before the service gives up.
	tries = 5
)

// ErrConfig reports an unusable [Config].
var ErrConfig = errors.New("restore: invalid config")

// Policy is what happens to the host after a power loss.
type Policy uint8

const (
	// StayOff leaves the host to its own firmware.
	StayOff Policy = iota
	// SwitchOn switches it on.
	SwitchOn
	// AsBefore switches it on if it was on before.
	AsBefore
)

// Host is the host as a client of the internal bus has it, such as a busview.View.
type Host interface {
	// Host returns nil if the state is not known.
	Host() *v1.HostState
	RequestPower(ctx context.Context, r bmcdev.PowerRequest) error
}

// Memory keeps whether the host was on, over a power loss.
type Memory interface {
	// WasOn is false if nothing was kept.
	WasOn() bool
	KeepOn(on bool) error
}

// Config configures a [Service].
type Config struct {
	Host   Host
	Memory Memory
	// Lost says whether the power was lost before this start.
	Lost bool
	// Policy is asked when it is time to act.
	Policy func() Policy
	// Delay is how long to wait with switching on. A random time of up to as
	// much again comes on top, so that the machines of a rack do not start all
	// at once.
	Delay func() time.Duration
	// Settle is how long the host has to be on or off to count. That keeps one
	// that flaps from wearing out the flash, and one that its own firmware
	// switches on from being switched off again.
	Settle time.Duration
	// Poll is the time between two looks at the host.
	Poll time.Duration
	// Retry is the time between two requests, if one is refused.
	Retry time.Duration
	// Log receives what is done. The default is the default logger.
	Log *slog.Logger
}

// Normalize fills defaults and reports whether the configuration is usable.
func (c *Config) Normalize() error {
	if c.Host == nil || c.Memory == nil || c.Policy == nil {
		return fmt.Errorf("%w: it needs a host, a memory and a policy", ErrConfig)
	}
	if c.Delay == nil {
		c.Delay = func() time.Duration { return 0 }
	}
	if c.Settle <= 0 {
		c.Settle = defaultSettle
	}
	if c.Poll <= 0 {
		c.Poll = defaultPoll
	}
	if c.Retry <= 0 {
		c.Retry = defaultRetry
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	return nil
}

// Service switches the host on after a power loss, and remembers its state for
// the next one.
type Service struct {
	cfg Config

	// waiting is until the host is on, or there is nothing to do. What the
	// host was before is kept as long.
	waiting bool
	at      time.Time // when to ask for it, zero until that is known
	tried   int

	on    bool
	known bool
	since time.Time // when on last changed
	kept  bool      // on is in the memory
	bad   bool      // the memory failed, which was logged
}

// New returns a service.
func New(cfg Config) (*Service, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return &Service{cfg: cfg, waiting: cfg.Lost}, nil
}

// Run does its work until ctx ends.
func (s *Service) Run(ctx context.Context) error {
	t := time.NewTicker(s.cfg.Poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			s.round(ctx)
		}
	}
}

func (s *Service) round(ctx context.Context) {
	switch s.cfg.Host.Host().GetPowerState() {
	case v1.PowerState_POWER_STATE_ON:
		s.look(true)
	case v1.PowerState_POWER_STATE_OFF:
		s.look(false)
	default:
		s.known = false // It is changing, or nobody knows.
		return
	}
	if s.on {
		s.waiting = false
	}
	if time.Since(s.since) < s.cfg.Settle {
		return
	}
	if s.waiting {
		s.restore(ctx)
		return
	}
	s.keep(ctx)
}

func (s *Service) look(on bool) {
	if s.known && s.on == on {
		return
	}
	s.kept = s.kept && s.on == on
	s.on, s.known, s.since = on, true, time.Now()
}

// restore switches a host on that is off, if the policy says so.
func (s *Service) restore(ctx context.Context) {
	p := s.cfg.Policy()
	if p == StayOff || p == AsBefore && !s.cfg.Memory.WasOn() {
		s.waiting = false
		return
	}
	if s.at.IsZero() {
		d := s.cfg.Delay()
		if d > 0 {
			d += rand.N(d)
		}
		s.at = time.Now().Add(d)
		if d > 0 {
			s.log(ctx, slog.LevelInfo, fmt.Sprintf("the power was lost, switching the host on in %s", d.Round(time.Second)))
		}
	}
	if s.tried >= tries || time.Now().Before(s.at) {
		return
	}
	err := s.cfg.Host.RequestPower(ctx, bmcdev.PowerRequest{Action: bmcdev.ActionOn, Actor: actor, Source: "power loss"})
	s.tried++
	s.at = time.Now().Add(s.cfg.Retry)
	if err != nil && s.tried == tries {
		s.log(ctx, slog.LevelError, fmt.Sprintf("the host stays off after the power loss: %v", err))
	}
}

// keep writes the state of the host down if it is a new one.
func (s *Service) keep(ctx context.Context) {
	if s.kept {
		return
	}
	if s.cfg.Memory.WasOn() != s.on {
		if err := s.cfg.Memory.KeepOn(s.on); err != nil {
			if !s.bad {
				s.log(ctx, slog.LevelWarn, fmt.Sprintf("the state of the host is not kept for a power loss: %v", err))
			}
			s.bad = true
			s.since = time.Now() // Try again later.
			return
		}
	}
	s.kept, s.bad = true, false
}

func (s *Service) log(ctx context.Context, level slog.Level, msg string) {
	s.cfg.Log.LogAttrs(ctx, level, msg, slog.String(keys.Component, component))
}
