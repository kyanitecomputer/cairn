// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package hostcom_test

import (
	"errors"
	"testing"

	"src.kyanite.computer/aspeed-go/hal/scu"
	"src.kyanite.computer/aspeed-go/hal/uartroute"
	"src.kyanite.computer/cairn/platform/ast2500/hostcom"
)

const (
	hicra = 0x1e78909c
	data  = 0x1e78f000
	lsr   = data + 0x14

	routes = 7<<25 | 7<<16
	idle   = 1 << 5 // the transmitter is empty
)

// chip keeps what is written. UART4 has received a character until it is read.
type chip struct {
	regs    map[uint32]uint32
	stuck   bool // HICRA does not change
	arrived string
	sent    string
}

func (c *chip) Read(addr uint32) uint32 {
	switch {
	case addr == lsr && c.arrived != "":
		return idle | 1
	case addr == lsr:
		return idle
	case addr == data && c.arrived != "":
		b := c.arrived[0]
		c.arrived = c.arrived[1:]
		return uint32(b)
	}
	return c.regs[addr]
}

func (c *chip) Write(addr, val uint32) {
	if addr == hicra && c.stuck {
		return
	}
	if addr == data {
		c.sent += string(rune(val))
	}
	c.regs[addr] = val
}

func TestLine(t *testing.T) {
	// The BMC typed when it crashed, and another route is in use.
	c := &chip{regs: map[uint32]uint32{hicra: 4<<25 | 6<<16 | 3}}
	var got string
	d, err := hostcom.Open(func(b []byte, _ bool) { got += string(b) }, scu.Unit{Registers: c}, c)
	if err != nil {
		t.Fatal(err)
	}
	if r := c.regs[hicra]; r != 4<<25|3 {
		t.Errorf("after Open: HICRA = %#x", r)
	}
	c.arrived = "login: "
	d.Interrupt()
	if got != "login: " {
		t.Errorf("received %q", got)
	}
	if err := d.TakeInput(true); err != nil || c.regs[hicra]&routes != 4<<25|6<<16 {
		t.Errorf("taken: %v, HICRA = %#x", err, c.regs[hicra])
	}
	c.sent = ""
	if _, err := d.Write([]byte("root\r")); err != nil || c.sent != "root\r" {
		t.Errorf("Write = %v, sent %q", err, c.sent)
	}
	if err := d.TakeInput(false); err != nil || c.regs[hicra]&routes != 4<<25 {
		t.Errorf("given back: %v, HICRA = %#x", err, c.regs[hicra])
	}
}

func TestStuckRoute(t *testing.T) {
	c := &chip{regs: map[uint32]uint32{}, stuck: true}
	if _, err := hostcom.Open(func([]byte, bool) {}, scu.Unit{Registers: c}, c); !errors.Is(err, uartroute.ErrIgnored) {
		t.Errorf("Open = %v", err)
	}
}
