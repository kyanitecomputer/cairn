// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package hostlines_test

import (
	"errors"
	"slices"
	"sync"
	"testing"

	"src.kyanite.computer/aspeed-go/hal/gpio"
	"src.kyanite.computer/aspeed-go/hal/scu"
	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/hostpower"
	"src.kyanite.computer/cairn/platform/ast2500/hostlines"
)

const (
	gpioBase = 0x1000
	scuBase  = 0x2000

	data, dir, latch = gpioBase, gpioBase + 0x4, gpioBase + 0xc0
	dataH            = gpioBase + 0x20
	scu8c            = scuBase + 0x8c
	scu70            = scuBase + 0x70
	scu7c            = scuBase + 0x7c

	powerGood gpio.Pin = 56
	d0, d1             = 1 << 24, 1 << 25
)

// chip is as much of the AST2500 as the lines need. dead makes it ignore the
// writes to its system control unit.
type chip struct {
	mu   sync.Mutex
	regs map[uint32]uint32
	in   uint32 // levels of the pins of port D that are inputs
	dead bool
}

func newChip() *chip {
	return &chip{regs: map[uint32]uint32{scu70: 1 << 21}, in: ^uint32(0)}
}

func (c *chip) Read(addr uint32) uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if addr == data {
		return c.regs[latch]&c.regs[dir] | c.in&^c.regs[dir]
	}
	return c.regs[addr]
}

func (c *chip) Write(addr, val uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case addr == data:
		addr = latch
	case addr == scuBase:
		if val != 1 {
			val = 1
		} else {
			val = 0
		}
	case addr > scuBase && c.dead:
		return
	case addr == scu7c:
		c.regs[scu70] &^= val
		return
	}
	c.regs[addr] = val
}

func (c *chip) open(buttons map[hostpower.Button]gpio.Pin) (*hostlines.Driver, error) {
	return hostlines.Open(hostlines.Config{PowerGood: powerGood, Buttons: buttons},
		gpio.New(gpio.Config{Base: gpioBase, Registers: c}), scu.Unit{Base: scuBase, Registers: c})
}

func mj11() map[hostpower.Button]gpio.Pin {
	return map[hostpower.Button]gpio.Pin{hostpower.NMIButton: 28, hostpower.PowerButton: 24, hostpower.ResetButton: 26}
}

func TestButtons(t *testing.T) {
	c := newChip()
	d, err := c.open(mj11())
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Buttons(); !slices.Equal(got, []hostpower.Button{hostpower.PowerButton, hostpower.ResetButton, hostpower.NMIButton}) {
		t.Errorf("Buttons = %v", got)
	}
	for b, out := range map[hostpower.Button]uint32{hostpower.PowerButton: d1, hostpower.ResetButton: d1 << 2, hostpower.NMIButton: d1 << 4} {
		if err := d.Press(b); err != nil {
			t.Fatal(err)
		}
		if low := ^c.Read(latch) & c.Read(dir); low != out {
			t.Errorf("button %v pulls %#x low, want %#x", b, low, out)
		}
		if err := d.Release(b); err != nil {
			t.Fatal(err)
		}
		if low := ^c.Read(latch) & c.Read(dir); low != 0 || c.Read(scu8c) != 0x700 {
			t.Errorf("after button %v: %#x low, SCU8C = %#x", b, low, c.Read(scu8c))
		}
	}
	if err := d.Press(hostpower.PowerButton); err != nil {
		t.Fatal(err)
	}
	d.Abandon()
	if c.Read(scu8c) != 0x700 {
		t.Errorf("after Abandon: SCU8C = %#x", c.Read(scu8c))
	}
}

func TestPowerGood(t *testing.T) {
	c := newChip()
	d, err := c.open(nil)
	if err != nil {
		t.Fatal(err)
	}
	for level, want := range map[uint32]bool{0: false, 1 << 24: true} {
		c.regs[dataH] = level
		if on, err := d.PowerGood(); err != nil || on != want {
			t.Errorf("PowerGood = %v, %v, want %v", on, err, want)
		}
	}
	if len(d.Buttons()) != 0 || !errors.Is(d.Press(hostpower.PowerButton), bmcdev.ErrPowerUnsupported) || d.Release(hostpower.PowerButton) != nil {
		t.Error("a board without buttons has some")
	}
	d.Abandon()
	if len(c.regs) != 2 {
		t.Errorf("watching writes registers: %x", c.regs)
	}
}

func TestSomebodyHoldsTheButton(t *testing.T) {
	c := newChip()
	d, err := c.open(mj11())
	if err != nil {
		t.Fatal(err)
	}
	c.in &^= d0
	if err := d.Press(hostpower.PowerButton); !errors.Is(err, bmcdev.ErrPowerBusy) {
		t.Errorf("Press = %v", err)
	}
}

// TestBrokenButtons leaves a host that can be watched.
func TestBrokenButtons(t *testing.T) {
	c := newChip()
	c.dead = true
	d, err := c.open(mj11())
	if err == nil || d == nil || len(d.Buttons()) != 0 {
		t.Fatalf("Open = %v, %v", d, err)
	}
	if _, err := d.PowerGood(); err != nil {
		t.Error(err)
	}
	if err := d.Press(hostpower.PowerButton); !errors.Is(err, bmcdev.ErrPowerUnsupported) {
		t.Errorf("Press = %v", err)
	}
	if d, err := hostlines.Open(hostlines.Config{PowerGood: 255}, gpio.New(gpio.Config{Registers: c}), scu.Unit{}); err == nil || d != nil {
		t.Errorf("a pin that does not exist: %v, %v", d, err)
	}
}

func TestExclusive(t *testing.T) {
	d, err := newChip().open(mj11())
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	fn := func() error { ran++; return nil }
	if err := errors.Join(d.Exclusive(fn), d.Press(hostpower.PowerButton)); err != nil {
		t.Fatal(err)
	}
	if err := d.Exclusive(fn); !errors.Is(err, bmcdev.ErrPowerBusy) {
		t.Errorf("during a press: %v", err)
	}
	if err := errors.Join(d.Release(hostpower.PowerButton), d.Exclusive(fn)); err != nil || ran != 2 {
		t.Errorf("after the press: %v, ran %d times", err, ran)
	}
}

func TestReady(t *testing.T) {
	const a3 = 1 << 3
	c := newChip()
	c.regs[dir] = a3 // of an earlier program
	d, err := hostlines.Open(hostlines.Config{PowerGood: powerGood, Ready: 3},
		gpio.New(gpio.Config{Base: gpioBase, Registers: c}), scu.Unit{Base: scuBase, Registers: c})
	if err != nil {
		t.Fatal(err)
	}
	if c.Read(dir) != 0 {
		t.Error("the BMC is ready before anybody said so")
	}
	if err := d.Announce(true); err != nil || c.Read(dir) != a3 || c.Read(latch)&a3 != 0 {
		t.Errorf("ready: %v, direction %#x, latch %#x", err, c.Read(dir), c.Read(latch))
	}
	if err := d.Announce(false); err != nil || c.Read(dir) != 0 {
		t.Errorf("not ready: %v, direction %#x", err, c.Read(dir))
	}
}
