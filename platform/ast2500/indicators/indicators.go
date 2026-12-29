// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package indicators is LEDs and the location button on GPIOs. All of them are
// active low.
package indicators

import (
	"errors"
	"fmt"

	"src.kyanite.computer/aspeed-go/hal/gpio"
	"src.kyanite.computer/cairn/pkg/indicator"
)

// Config is how the board is wired. 0 is for what it does not have.
type Config struct {
	Heartbeat, Location, Power, Fault gpio.Pin
	// Button is the location button.
	Button gpio.Pin
}

// Driver implements [indicator.Driver].
type Driver struct {
	leds   map[indicator.LED]*gpio.Line
	button *gpio.Line // nil without one
}

var _ indicator.Driver = (*Driver)(nil)

// Open takes the pins and turns the LEDs off. A reset turns them off too.
func Open(cfg Config, pins *gpio.Controller) (*Driver, error) {
	d := &Driver{leds: make(map[indicator.LED]*gpio.Line)}
	for led, pin := range map[indicator.LED]gpio.Pin{
		indicator.Heartbeat: cfg.Heartbeat, indicator.Location: cfg.Location,
		indicator.Power: cfg.Power, indicator.Fault: cfg.Fault,
	} {
		if pin == 0 {
			continue
		}
		l, err := pins.Line(pin)
		if err == nil {
			err = errors.Join(l.KeepOverReset(false), l.Drive(true))
		}
		if err != nil {
			return nil, fmt.Errorf("LED on %s: %w", pin, err)
		}
		d.leds[led] = l
	}
	if cfg.Button == 0 {
		return d, nil
	}
	b, err := pins.Line(cfg.Button)
	if err == nil {
		err = b.Release()
	}
	if err != nil {
		return nil, fmt.Errorf("location button on %s: %w", cfg.Button, err)
	}
	d.button = b
	return d, nil
}

// Set implements [indicator.Driver].
func (d *Driver) Set(led indicator.LED, lit bool) error {
	l, ok := d.leds[led]
	if !ok {
		return nil
	}
	return l.Drive(!lit)
}

// Held implements [indicator.Driver].
func (d *Driver) Held() (bool, error) {
	if d.button == nil {
		return false, nil
	}
	high, err := d.button.IsHigh()
	return !high, err
}
