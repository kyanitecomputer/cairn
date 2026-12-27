// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package chassis follows the power of a host that has an input for it. It
// cannot switch the host.
package chassis

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/core/operator"
	"src.kyanite.computer/core/telemetry/keys"
)

const (
	defaultPoll   = 100 * time.Millisecond
	defaultSettle = 10 * time.Millisecond

	// logBurst changes are logged one by one. After that they are counted,
	// and logEvery apart one record tells how many there were: an input that
	// flaps must not push everything else out of the logbook.
	logBurst = 16
	logEvery = 15 * time.Minute
)

// ErrConfig reports a [Config] without a power good input.
var ErrConfig = errors.New("chassis: no power good input")

// Input is a digital input.
type Input interface {
	// IsHigh reports the level of the input.
	IsHigh() (bool, error)
}

// Config configures a [Driver].
type Config struct {
	// Model is the board model.
	Model string
	// PowerGood is high while the supplies of the host are up.
	PowerGood Input
	// Poll is the time between two looks at the power good input.
	Poll time.Duration
	// Settle is how long the input must keep a level that differs from the
	// known state.
	Settle time.Duration
	// Log receives the changes. The default is the default logger at the time
	// of [Driver.Run].
	Log *slog.Logger
}

// DefaultConfig returns the times for the board. PowerGood has to be set.
func DefaultConfig() Config { return Config{Poll: defaultPoll, Settle: defaultSettle} }

// Normalize fills defaults and reports whether the configuration is usable.
func (c *Config) Normalize() error {
	if c.PowerGood == nil {
		return ErrConfig
	}
	if c.Poll <= 0 {
		c.Poll = defaultPoll
	}
	if c.Settle <= 0 {
		c.Settle = defaultSettle
	}
	return nil
}

// Driver follows the power of a host.
type Driver struct {
	cfg   Config
	state atomic.Uint32 // a bmcdev.PowerState
}

var _ bmcdev.Chassis = (*Driver)(nil)

// New returns the driver. It does not look at the input: the state is unknown
// until [Driver.Run] runs.
func New(cfg Config) (*Driver, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return &Driver{cfg: cfg}, nil
}

// Services returns the service that follows the host.
func (d *Driver) Services() []operator.Service {
	return []operator.Service{operator.PermanentFunc("chassis", d.Run)}
}

// Model returns the board model.
func (d *Driver) Model() string { return d.cfg.Model }

// Power returns the power state of the host.
func (d *Driver) Power() bmcdev.PowerState { return bmcdev.PowerState(d.state.Load()) }

// SetPower refuses: the driver has no power control yet.
func (*Driver) SetPower(bool) error { return bmcdev.ErrPowerUnsupported }

// Run follows the power state and logs its changes until ctx ends.
func (d *Driver) Run(ctx context.Context) error {
	log := d.cfg.Log
	if log == nil {
		log = slog.Default()
	}
	if first := d.level(); d.state.CompareAndSwap(uint32(bmcdev.PowerUnknown), uint32(first)) {
		log.LogAttrs(ctx, slog.LevelInfo, "host power is "+first.String(), slog.String(keys.Component, "chassis"))
	}
	t := time.NewTicker(d.cfg.Poll)
	defer t.Stop()
	changes := changeLog{log: log}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
		changes.flush(ctx, d.Power())
		is := d.level()
		if is == d.Power() {
			continue
		}
		time.Sleep(d.cfg.Settle)
		if d.level() != is {
			continue
		}
		was := bmcdev.PowerState(d.state.Swap(uint32(is)))
		changes.change(ctx, was, is)
	}
}

// changeLog logs the changes of the power state, within logBurst and logEvery.
// What matters is in the messages, as the logbook keeps no attributes.
type changeLog struct {
	log     *slog.Logger
	paid    time.Time // until when the records written so far use up logEvery
	counted int       // changes since the last record
}

func (l *changeLog) change(ctx context.Context, from, to bmcdev.PowerState) {
	if l.counted > 0 || !l.pay() {
		l.counted++
		return
	}
	l.log.LogAttrs(ctx, slog.LevelInfo, "host power changed to "+to.String(),
		slog.String(keys.Component, "chassis"),
		slog.String("from", from.String()), slog.String("to", to.String()))
}

// flush writes how many changes were counted, once a record is due again.
func (l *changeLog) flush(ctx context.Context, is bmcdev.PowerState) {
	if l.counted == 0 || !l.pay() {
		return
	}
	l.log.LogAttrs(ctx, slog.LevelWarn, fmt.Sprintf("host power changed %d more times", l.counted),
		slog.String(keys.Component, "chassis"), slog.String("to", is.String()))
	l.counted = 0
}

func (l *changeLog) pay() bool {
	now := time.Now()
	if l.paid.Before(now) {
		l.paid = now
	}
	if l.paid.Sub(now) > (logBurst-1)*logEvery {
		return false
	}
	l.paid = l.paid.Add(logEvery)
	return true
}

func (d *Driver) level() bmcdev.PowerState {
	on, err := d.cfg.PowerGood.IsHigh()
	switch {
	case err != nil:
		return bmcdev.PowerUnknown
	case on:
		return bmcdev.PowerOn
	}
	return bmcdev.PowerOff
}
