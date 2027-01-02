// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package measure reads the supply rails and fans of a board with the ADC and the
// tachometers of the AST2500, and temperatures over I2C. It drives the fans if the
// board says so.
package measure

import (
	"errors"
	"fmt"
	"log/slog"
	"math"

	"src.kyanite.computer/aspeed-go/hal/adc"
	"src.kyanite.computer/aspeed-go/hal/i2c/sbtsi"
	"src.kyanite.computer/aspeed-go/hal/i2c/tmp75"
	"src.kyanite.computer/aspeed-go/hal/pwmtach"
	"src.kyanite.computer/cairn/pkg/control"
	"src.kyanite.computer/core/telemetry/keys"
	hali2c "src.kyanite.computer/embedded-go-hal/i2c"
)

// ErrKind reports a sensor that needs something else.
var ErrKind = errors.New("measure: not a sensor of the ADC, a tachometer or I2C")

// Config configures [New].
type Config struct {
	// ADC and Tach are the engines. New sets their channels.
	ADC  adc.Config
	Tach pwmtach.Config
	// Bus returns an I2C bus, for the temperatures.
	Bus func(n uint32) (hali2c.Bus, error)
	// Sensors are what there is to measure.
	Sensors []control.Sensor
	// Fans are the fans of the board, and Drive is [PWM] on a board on which
	// driving them was tried. Without it nothing in the image takes a PWM pin.
	Fans  []control.Fan
	Drive func(*pwmtach.Controller) Outputs
	Log   *slog.Logger
}

// Outputs are the PWM outputs. Abandon lets go of all of them before a reset,
// without a lock and without allocating.
type Outputs interface {
	SetDuty(n, duty int) error
	Release(n int) error
	Abandon()
}

// PWM drives fans with the outputs of c.
func PWM(c *pwmtach.Controller) Outputs { return pwmtach.Drive(c) }

// Driver reads the sensors and drives the fans.
type Driver struct {
	temperatures map[place]func() (int32, error)

	adc  *adc.Engine
	tach *pwmtach.Controller
	out  Outputs // nil if the fans may not be driven
}

// place is where a temperature is measured.
type place struct {
	kind      control.Kind
	bus, addr uint32
}

var (
	_ control.Driver = (*Driver)(nil)
	_ control.Holder = (*Driver)(nil)
)

// New starts the engines that the sensors need.
func New(cfg Config) (*Driver, error) {
	d := Driver{temperatures: make(map[place]func() (int32, error))}
	for _, s := range cfg.Sensors {
		switch {
		case s.Kind == control.ADC && s.Channel < adc.NumChannels:
			cfg.ADC.Channels |= 1 << s.Channel
		case s.Kind == control.Tach && s.Channel < pwmtach.NumTachs:
			cfg.Tach.Tachs |= 1 << s.Channel
		case (s.Kind == control.TMP75 || s.Kind == control.SBTSI) && cfg.Bus != nil:
			read, err := cfg.temperature(s)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", s.Name, err)
			}
			d.temperatures[place{s.Kind, s.Bus, s.Address}] = read
		default:
			return nil, fmt.Errorf("%s: %w", s.Name, ErrKind)
		}
	}
	var err error
	if cfg.ADC.Channels != 0 {
		if d.adc, err = adc.New(cfg.ADC); err != nil {
			return nil, err
		}
		cfg.Log.Info("ADC calibrated", slog.String(keys.Component, "sensor"), slog.Int("offset", d.adc.Offset()))
	}
	if cfg.Drive != nil {
		for i, f := range cfg.Fans {
			if f.PWM >= pwmtach.NumOutputs {
				return nil, fmt.Errorf("%s: %w", f.Name, pwmtach.ErrOutput)
			}
			cfg.Tach.Outputs |= 1 << f.PWM
			if i == 0 || f.MinDuty < cfg.Tach.MinDuty {
				cfg.Tach.MinDuty = f.MinDuty
			}
		}
	}
	if cfg.Tach.Tachs != 0 {
		if d.tach, err = pwmtach.New(cfg.Tach); err != nil {
			return nil, err
		}
		if cfg.Tach.Outputs != 0 {
			d.out = cfg.Drive(d.tach)
		}
	}
	return &d, nil
}

func (c *Config) temperature(s control.Sensor) (func() (int32, error), error) {
	bus, err := c.Bus(s.Bus)
	if err != nil {
		return nil, err
	}
	addr := uint16(min(s.Address, math.MaxUint16)) // The drivers refuse what is no address.
	if s.Kind == control.SBTSI {
		t, err := sbtsi.New(bus, addr)
		if err != nil {
			return nil, err
		}
		return t.Temperature, nil
	}
	t, err := tmp75.New(bus, addr)
	if err != nil {
		return nil, err
	}
	return t.Temperature, nil
}

// Read implements [control.Driver]. For a fan that stands still it takes seconds.
func (d *Driver) Read(s control.Sensor) (int32, error) {
	switch {
	case s.Kind == control.ADC && d.adc != nil:
		ch, err := d.adc.Channel(int(s.Channel))
		if err != nil {
			return 0, err
		}
		v, err := ch.Read()
		return int32(v.Value), err
	case s.Kind == control.Tach && d.tach != nil:
		v, err := d.tach.RPM(int(s.Channel))
		return int32(v), err
	}
	if read := d.temperatures[place{s.Kind, s.Bus, s.Address}]; read != nil {
		return read()
	}
	return 0, ErrKind
}

// Held implements [control.Holder].
func (d *Driver) Held() bool { return d.out == nil }

// SetDuty implements [control.Driver].
func (d *Driver) SetDuty(pwm uint32, percent int) error {
	if d.out == nil {
		return errors.ErrUnsupported
	}
	return d.out.SetDuty(int(pwm), percent)
}

// Release implements [control.Driver]. Without outputs no pin was ever taken.
func (d *Driver) Release(pwm uint32) error {
	if d.out == nil {
		return nil
	}
	return d.out.Release(int(pwm))
}

// Abandon lets go of all fans before a reset of the BMC, whatever state the
// program is in.
func (d *Driver) Abandon() {
	if d.out != nil {
		d.out.Abandon()
	}
}
