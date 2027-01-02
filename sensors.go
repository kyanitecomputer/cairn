// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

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
	cc := control.Config{Sensors: c.descriptions(), Fans: c.Fans, HostOn: func() bool { return false }}
	if err := cc.Normalize(); err != nil {
		return fmt.Errorf("%w: %w", ErrConfig, err)
	}
	for _, f := range c.Fans {
		if f.Name != f.Tach {
			return fmt.Errorf("%w: the fan %q has to be called %q, as its tachometer", ErrConfig, f.Name, f.Tach)
		}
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
	host := func() bmcdev.PowerState { return hostSupplied(b.measure) }
	platform, ok := b.cfg.Platform.(Measurer)
	if !ok {
		return nil // then there is no sensor either, see Normalize
	}
	var errs []error
	for i := range b.cfg.Control {
		c := &b.cfg.Control[i]
		hw, err := platform.Measure(c.descriptions(), c.Fans)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.Name, err))
		}
		read := measured(hw)
		if err == nil && len(c.Fans) > 0 {
			l, lerr := control.NewLocal(control.Config{Sensors: c.descriptions(), Fans: c.Fans, HostOn: b.hostRuns}, hw)
			if lerr != nil {
				errs = append(errs, lerr)
				continue
			}
			// The loop is the only one that touches the hardware of the group.
			b.loops = append(b.loops, fanLoop{c.Name + "-loop", l})
			read = lastReading(l)
		}
		m, merr := c.monitor(read, err, host, slog.Default())
		if merr != nil {
			errs = append(errs, merr)
			continue
		}
		b.sensors = append(b.sensors, m)
	}
	return errors.Join(errs...)
}

// reader returns the value of a sensor in its unit.
type reader func(control.Sensor) (float64, error)

// measured reads with hw.
func measured(hw control.Driver) reader {
	return func(s control.Sensor) (float64, error) {
		raw, err := hw.Read(s)
		return float64(s.Scale(raw)) / 1000, err
	}
}

// lastReading has what a loop read last.
func lastReading(l *control.Local) reader {
	return func(s control.Sensor) (float64, error) {
		rs := l.Readings()
		i := slices.IndexFunc(rs, func(r control.Reading) bool { return r.Name == s.Name })
		switch {
		case i < 0:
			return 0, control.ErrNotRead
		case rs[i].Err == nil && time.Since(rs[i].Time) > oldReading:
			return 0, errOldReading
		}
		return float64(rs[i].Value) / 1000, rs[i].Err
	}
}

// monitor returns the monitor of the group, which reads its sensors with read. If
// broken is not nil, that cannot work and broken is why.
func (c *Control) monitor(read reader, broken error, host func() bmcdev.PowerState, log *slog.Logger) (*sensor.Monitor, error) {
	cfg := sensor.DefaultConfig()
	cfg.Host, cfg.Log = host, log
	for i, s := range c.Sensors {
		// The group is read as a whole, as often as its fastest sensor asks for.
		if i == 0 || s.Interval < cfg.Interval {
			cfg.Interval = s.Interval
		}
		if len(c.Fans) > 0 {
			// A second look only tells something new after the loop has read again.
			cfg.Confirm = max(cfg.Confirm, 2*s.Interval)
		}
		cfg.Sensors = append(cfg.Sensors, sensor.Sensor{
			ID: s.Name, Name: s.Name, Unit: unitOf(s.Kind), Limits: s.Limits, HostOnly: s.HostOnly,
			Read: func() (float64, error) {
				if broken != nil {
					return 0, broken
				}
				return read(s.Sensor)
			},
		})
	}
	return sensor.New(cfg)
}

// fanLoop is a control loop and the name of its service.
type fanLoop struct {
	name string
	*control.Local
}

// hostRuns is what the fans go by. It asks the owner of the state, as fans have to
// work without the bus. If the state is not known they run at full speed.
func (b *BMC) hostRuns() bool {
	if b.host == nil {
		return false
	}
	p := b.host.Power()
	return p == bmcdev.PowerOn || p == bmcdev.PoweringOff
}

// fans returns what each fan does.
func (b *BMC) fans() []control.FanStatus {
	var fs []control.FanStatus
	for _, l := range b.loops {
		fs = append(fs, l.Fans()...)
	}
	return fs
}

// oldReading is how long the loop may take to read its sensors once. A fan that
// stands still takes two seconds.
const oldReading = 15 * time.Second

var errOldReading = errors.New("the control loop does not read it")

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
