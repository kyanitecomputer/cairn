// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package hostlines is the wiring of an AST2500 to its host: the power good
// input, and the buttons of the front panel, which the BMC can press.
package hostlines

import (
	"errors"
	"fmt"
	"sync"

	"src.kyanite.computer/aspeed-go/hal/frontpanel"
	"src.kyanite.computer/aspeed-go/hal/gpio"
	"src.kyanite.computer/aspeed-go/hal/scu"
	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/hostpower"
	"src.kyanite.computer/cairn/pkg/panel"
)

// Config is how the board is wired.
type Config struct {
	// PowerGood is high while the supplies of the host are up.
	PowerGood gpio.Pin
	// Ready tells the host that the BMC is ready for it. It is low then, and
	// otherwise the board pulls it up. 0 is for a board without.
	Ready gpio.Pin
	// Buttons are the pins on the side of the front panel, see package
	// frontpanel. A host without them can only be watched.
	Buttons map[bmcdev.Button]gpio.Pin
}

// Driver implements [hostpower.Driver].
type Driver struct {
	good    *gpio.Line
	ready   *gpio.Line // nil without one
	pins    map[bmcdev.Button]gpio.Pin
	panel   *frontpanel.Panel // nil without buttons
	buttons []bmcdev.Button

	mu      sync.Mutex // held while the buttons are used
	pressed bool
}

var _ interface {
	hostpower.Driver
	hostpower.Announcer
	hostpower.Panel
	panel.Lines
} = (*Driver)(nil)

// Open takes the pins. If only the buttons do not work, it returns a driver
// without them and the error.
func Open(cfg Config, pins *gpio.Controller, unit scu.Unit) (*Driver, error) {
	good, err := pins.Line(cfg.PowerGood)
	if err != nil {
		return nil, err
	}
	d := &Driver{good: good, pins: cfg.Buttons}
	if cfg.Ready != 0 {
		if d.ready, err = pins.Line(cfg.Ready); err != nil {
			return nil, err
		}
		// After a reset the BMC is not ready, so the pin must not outlast one.
		if err := errors.Join(d.ready.Release(), d.ready.KeepOverReset(false)); err != nil {
			return nil, fmt.Errorf("the ready line: %w", err)
		}
	}
	if len(cfg.Buttons) == 0 {
		return d, nil
	}
	front := frontpanel.Config{GPIO: pins, SCU: unit}
	var buttons []bmcdev.Button
	for _, b := range []bmcdev.Button{bmcdev.PowerButton, bmcdev.ResetButton, bmcdev.NMIButton} {
		if pin, ok := cfg.Buttons[b]; ok {
			buttons, front.Buttons = append(buttons, b), append(front.Buttons, pin)
		}
	}
	d.panel, err = frontpanel.New(front)
	if err != nil {
		d.panel = nil
		return d, fmt.Errorf("the buttons of the host: %w", err)
	}
	d.buttons = buttons
	return d, nil
}

// PowerGood implements [hostpower.Driver].
func (d *Driver) PowerGood() (bool, error) { return d.good.IsHigh() }

// Announce implements [hostpower.Announcer].
func (d *Driver) Announce(ready bool) error {
	switch {
	case d.ready == nil:
		return nil
	case ready:
		return d.ready.Drive(false)
	}
	return d.ready.Release()
}

// Buttons implements [hostpower.Driver].
func (d *Driver) Buttons() []bmcdev.Button { return d.buttons }

// Press implements [hostpower.Driver].
func (d *Driver) Press(b bmcdev.Button) error {
	if d.panel == nil {
		return bmcdev.ErrPowerUnsupported
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	err := d.panel.Press(d.pins[b])
	d.pressed = d.pressed || err == nil
	if errors.Is(err, frontpanel.ErrHeld) {
		return fmt.Errorf("%w: somebody holds the button on the front panel", bmcdev.ErrPowerBusy)
	}
	return err
}

// Release implements [hostpower.Driver].
func (d *Driver) Release(b bmcdev.Button) error {
	if d.panel == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	err := d.panel.Release(d.pins[b])
	d.pressed = d.pressed && err != nil
	return err
}

// Exclusive runs fn while nobody presses or releases a button, and refuses while
// one is pressed. fn has to leave the pins as it found them.
func (d *Driver) Exclusive(fn func() error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pressed {
		return bmcdev.ErrPowerBusy
	}
	return fn()
}

// Held implements [hostpower.Panel] and [panel.Lines].
func (d *Driver) Held(b bmcdev.Button) (bool, error) {
	if d.panel == nil {
		return false, bmcdev.ErrPowerUnsupported
	}
	return d.panel.Held(d.pins[b])
}

// TakeOver implements [panel.Lines].
func (d *Driver) TakeOver() error {
	if d.panel == nil {
		return bmcdev.ErrPowerUnsupported
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	err := d.panel.TakeOver()
	if errors.Is(err, frontpanel.ErrHeld) {
		return errors.Join(panel.ErrHeld, err)
	}
	return err
}

// PassOn implements [panel.Lines].
func (d *Driver) PassOn() error {
	if d.panel == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.panel.PassOn()
}

// Abandon gives the buttons back to the front panel before a reset of the BMC,
// whatever state the program is in. It does not allocate.
func (d *Driver) Abandon() {
	if d.panel != nil {
		d.panel.Abandon()
	}
}
