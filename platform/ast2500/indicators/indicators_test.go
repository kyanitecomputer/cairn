// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package indicators_test

import (
	"testing"

	"src.kyanite.computer/aspeed-go/hal/gpio"
	"src.kyanite.computer/cairn/pkg/indicator"
	"src.kyanite.computer/cairn/platform/ast2500/indicators"
)

const (
	base                       = 0x1000
	dataE, dirE, latchE        = base + 0x20, base + 0x24, base + 0xc4
	dataQ, dirQ                = base + 0x80, base + 0x84
	g0, g1, g3          uint32 = 1 << 16, 1 << 17, 1 << 19
	q6                  uint32 = 1 << 6
)

// chip keeps what is written. The latch of E to H reads back as its data.
type chip map[uint32]uint32

func (c chip) Read(addr uint32) uint32 { return c[addr] }

func (c chip) Write(addr, val uint32) {
	if addr == dataE {
		c[latchE] = val
	}
	c[addr] = val
}

func TestLEDs(t *testing.T) {
	c := chip{dirE: g0, dirQ: q6, dataQ: q6}
	d, err := indicators.Open(indicators.Config{Heartbeat: 48, Location: 49, Fault: 51, Button: 134}, gpio.New(gpio.Config{Base: base, Registers: c}))
	if err != nil {
		t.Fatal(err)
	}
	if on := g0 | g1 | g3; c[dirE] != on || c[latchE] != on || c[dirQ] != 0 {
		t.Errorf("after Open: direction %#x, level %#x, button %#x", c[dirE], c[latchE], c[dirQ])
	}
	if err := d.Set(indicator.Location, true); err != nil || c[latchE] != g0|g3 {
		t.Errorf("lit: %v, level %#x", err, c[latchE])
	}
	if err := d.Set(indicator.Location, false); err != nil || c[latchE] != g0|g1|g3 {
		t.Errorf("dark: %v, level %#x", err, c[latchE])
	}
	if err := d.Set(indicator.Power, true); err != nil || c[latchE] != g0|g1|g3 {
		t.Errorf("an LED that is not there: %v, level %#x", err, c[latchE])
	}
	for level, want := range map[uint32]bool{q6: false, 0: true} {
		c[dataQ] = level
		if held, err := d.Held(); err != nil || held != want {
			t.Errorf("level %#x: held = %v, %v", level, held, err)
		}
	}
}

func TestWrongPins(t *testing.T) {
	for _, cfg := range []indicators.Config{{Power: 255}, {Fault: 176}, {Button: 255}} {
		if d, err := indicators.Open(cfg, gpio.New(gpio.Config{Base: base, Registers: chip{}})); err == nil {
			t.Errorf("Open(%+v) = %v", cfg, d)
		}
	}
	d, err := indicators.Open(indicators.Config{}, gpio.New(gpio.Config{Base: base, Registers: chip{}}))
	if err != nil {
		t.Fatal(err)
	}
	if held, err := d.Held(); held || err != nil {
		t.Errorf("a board without a button: %v, %v", held, err)
	}
}
