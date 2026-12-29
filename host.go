// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"context"
	"errors"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/busview"
	"src.kyanite.computer/cairn/pkg/hostpower"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

// brokenLines are lines to a host that did not open.
type brokenLines struct{ err error }

func (l brokenLines) PowerGood() (bool, error)     { return false, l.err }
func (brokenLines) Buttons() []hostpower.Button    { return nil }
func (l brokenLines) Press(hostpower.Button) error { return l.err }
func (brokenLines) Release(hostpower.Button) error { return nil }

// startHost makes the machine that owns the power of the host. An error is why
// not all of the lines work.
func (b *BMC) startHost() error {
	if b.cfg.Host.Lines == nil {
		return nil
	}
	lines, broken := b.cfg.Host.Lines.Open()
	if lines == nil {
		if broken == nil {
			broken = errors.New("the lines to the host have no driver")
		}
		lines = brokenLines{broken}
	}
	cfg := hostpower.DefaultConfig()
	cfg.Driver, cfg.Timing = lines, b.cfg.Host.Timing
	cfg.Changed = func(s hostpower.Status) {
		if b.states != nil && b.host != nil {
			b.states.SetHost(s, b.host.PowerActions())
		}
	}
	m, err := hostpower.New(cfg)
	if err != nil {
		return errors.Join(broken, err)
	}
	b.host = m
	cfg.Changed(m.Status()) // New has not told it, as there was no machine yet.
	return broken
}

// power carries out a request that came over the bus.
func (b *BMC) power(ctx context.Context, r bmcdev.PowerRequest) error {
	if b.host == nil {
		return bmcdev.ErrPowerUnsupported
	}
	return b.host.RequestPower(ctx, r)
}

// drainHost lets go of the buttons before the BMC restarts.
func (b *BMC) drainHost(ctx context.Context) error {
	if b.host == nil {
		return nil
	}
	return b.host.Drain(ctx)
}

// hostSupplied is what the sensors go by: whether the supplies of the host are
// up. They still are while it shuts down.
func hostSupplied(v *busview.View) bmcdev.PowerState {
	switch v.Host().GetPowerState() {
	case v1.PowerState_POWER_STATE_ON, v1.PowerState_POWER_STATE_POWERING_OFF:
		return bmcdev.PowerOn
	case v1.PowerState_POWER_STATE_OFF, v1.PowerState_POWER_STATE_POWERING_ON:
		return bmcdev.PowerOff
	}
	return bmcdev.PowerUnknown
}
