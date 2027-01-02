// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/busview"
	"src.kyanite.computer/cairn/pkg/indicator"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

// startIndicators makes the service for the LEDs.
func (b *BMC) startIndicators() error {
	if b.cfg.Indicators == nil {
		return nil
	}
	d, err := b.cfg.Indicators.Open()
	if err != nil {
		return err
	}
	cfg := indicator.Config{
		Driver: d, State: func() indicator.State { return shown(b.leds) },
		Pulse: func() uint64 { return b.op.Ticks() },
	}
	if b.states != nil {
		cfg.Changed = b.states.SetLocation
	}
	if b.indicators, err = indicator.New(cfg); err != nil {
		return err
	}
	if b.states != nil {
		b.states.SetLocation(false)
	}
	return nil
}

// setLocation carries out a request that came over the bus.
func (b *BMC) setLocation(on bool, account, source string) error {
	if b.indicators == nil {
		return busview.ErrNoLocation
	}
	b.indicators.SetLocation(on, account, source)
	return nil
}

// shown is what the LEDs tell. A BMC that knows nothing of itself is one to look
// at.
func shown(v *busview.View) indicator.State {
	s := indicator.State{HostOn: hostSupplied(v) == bmcdev.PowerOn}
	bmc := busview.BMCHealth(v.BMC())
	switch worst := max(bmc, busview.SensorHealth(v.Sensors()), busview.FanHealth(v.Fans())); {
	case worst == v1.Health_HEALTH_CRITICAL || v.Host().GetFault():
		s.Worst = indicator.Critical
	case worst == v1.Health_HEALTH_WARNING || bmc == v1.Health_HEALTH_UNSPECIFIED:
		s.Worst = indicator.Warning
	}
	return s
}
