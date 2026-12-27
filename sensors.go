// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"errors"
	"fmt"
	"log/slog"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/control"
	"src.kyanite.computer/cairn/pkg/sensor"
)

func (c *Control) normalize(p Platform) error {
	if _, ok := p.(Measurer); !ok {
		return fmt.Errorf("%w: sensors on a platform that cannot read any", ErrConfig)
	}
	if c.Name == "" {
		return fmt.Errorf("%w: sensors without a name for their service", ErrConfig)
	}
	cc := control.Config{Sensors: c.descriptions(), HostOn: func() bool { return false }}
	if err := cc.Normalize(); err != nil {
		return fmt.Errorf("%w: %w", ErrConfig, err)
	}
	for i, s := range cc.Sensors {
		c.Sensors[i].Sensor = s
	}
	return nil
}

func (c *Control) descriptions() []control.Sensor {
	ds := make([]control.Sensor, len(c.Sensors))
	for i, s := range c.Sensors {
		ds[i] = s.Sensor
	}
	return ds
}

// startSensors makes a monitor for each group. The sensors of a group that does
// not start are unavailable and say why.
func (b *BMC) startSensors() error {
	host := func() bmcdev.PowerState { return bmcdev.PowerUnknown }
	if b.cfg.Host != nil {
		host = b.cfg.Host.Power
	}
	platform, ok := b.cfg.Platform.(Measurer)
	if !ok {
		return nil // then there is no sensor either, see Normalize
	}
	var errs []error
	for i := range b.cfg.Control {
		c := &b.cfg.Control[i]
		hw, err := platform.Measure(c.descriptions())
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.Name, err))
		}
		m, merr := c.monitor(hw, err, host, slog.Default())
		if merr != nil {
			errs = append(errs, merr)
			continue
		}
		b.sensors = append(b.sensors, m)
	}
	return errors.Join(errs...)
}

// monitor returns the monitor of the group, which reads its sensors with hw. If
// broken is not nil, there is no hw and broken is why.
func (c *Control) monitor(hw control.Driver, broken error, host func() bmcdev.PowerState, log *slog.Logger) (*sensor.Monitor, error) {
	cfg := sensor.DefaultConfig()
	cfg.Host, cfg.Log = host, log
	for i, s := range c.Sensors {
		// The group is read as a whole, as often as its fastest sensor asks for.
		if i == 0 || s.Interval < cfg.Interval {
			cfg.Interval = s.Interval
		}
		cfg.Sensors = append(cfg.Sensors, sensor.Sensor{
			ID: s.Name, Name: s.Name, Unit: unitOf(s.Kind), Limits: s.Limits, HostOnly: s.HostOnly,
			Read: func() (float64, error) {
				if broken != nil {
					return 0, broken
				}
				raw, err := hw.Read(s.Sensor)
				return float64(s.Scale(raw)) / 1000, err
			},
		})
	}
	return sensor.New(cfg)
}

// unitOf returns what sensors of a kind measure in.
func unitOf(k control.Kind) sensor.Unit {
	switch k {
	case control.ADC:
		return sensor.Volts
	case control.Tach:
		return sensor.RPM
	}
	return sensor.Celsius
}

// readings returns the last reading of each sensor.
func (b *BMC) readings() []sensor.Reading {
	var rs []sensor.Reading
	for _, m := range b.sensors {
		rs = append(rs, m.Readings()...)
	}
	return rs
}
