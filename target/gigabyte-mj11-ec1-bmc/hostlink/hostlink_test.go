// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package hostlink_test

import (
	"bytes"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"src.kyanite.computer/aspeed-go/hal/hostbridge"
	"src.kyanite.computer/aspeed-go/hal/scu"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/hostlink"
)

const (
	scu00 = 0x1e6e2000
	scu2c = 0x1e6e202c
	scu84 = 0x1e6e2084
	scu90 = 0x1e6e2090
	hicrb = 0x1e789100
)

// fake is the SCU, which ignores writes while it is locked, and the LPC
// controller. Writes to the addresses in stuck are lost.
type fake struct {
	regs   map[uint32]uint32
	stuck  map[uint32]bool
	writes []uint32
}

func newFake() *fake {
	return &fake{stuck: map[uint32]bool{}, regs: map[uint32]uint32{
		scu00: 1, 0x1e6e2004: 0xf7cfe6d8, scu2c: 0x00200000, 0x1e6e2180: 0x000c007b,
		scu84: 0x0000f000, scu90: 0x0fff0030, 0x1e789080: 0x400,
	}}
}

func (f *fake) Read(addr uint32) uint32 { return f.regs[addr] }

func (f *fake) Write(addr, val uint32) {
	f.writes = append(f.writes, addr)
	switch {
	case f.stuck[addr]:
	case addr == scu00:
		f.regs[addr] = 0
		if val == 0x1688a8a8 {
			f.regs[addr] = 1
		}
	case addr&^0xfff == scu00 && f.regs[scu00] == 0:
	default:
		f.regs[addr] = val
	}
}

func (f *fake) config() hostlink.Config {
	cfg := hostlink.Config{Bridges: hostbridge.DefaultConfig()}
	cfg.Bridges.SCU, cfg.Bridges.Registers = scu.Unit{Registers: f}, f
	return cfg
}

func logged(r hostlink.Result) string {
	var b bytes.Buffer
	r.Log(slog.New(slog.NewTextHandler(&b, nil)))
	return b.String()
}

func TestSetup(t *testing.T) {
	f := newFake()
	r := hostlink.Setup(f.config())
	if r.Bridges != nil || r.Pins != nil || !r.SCUWasOpen || f.regs[scu00] != 0 {
		t.Fatalf("Setup = %+v, SCU00 = %d", r, f.regs[scu00])
	}
	if err := hostbridge.Check(f.config().Bridges); err != nil {
		t.Error(err)
	}
	if f.regs[scu84] != 0x00fff000 || f.regs[scu90] != 0x0fff0000 {
		t.Errorf("SCU84 = %#x, SCU90 = %#x", f.regs[scu84], f.regs[scu90])
	}
	if f.writes[0] != hicrb {
		t.Errorf("the first write is to %#x, want the Super I/O bridge", f.writes[0])
	}
	if last := f.writes[len(f.writes)-1]; last != scu00 {
		t.Errorf("the last write is to %#x, want the lock", last)
	}
	if out := logged(r); strings.Count(out, "\n") != 1 || !strings.Contains(out, "host bridges closed") {
		t.Errorf("log %q", out)
	}

	n := len(f.writes)
	if r := hostlink.Setup(f.config()); r.Bridges != nil || r.Pins != nil || r.SCUWasOpen || len(f.writes) != n {
		t.Errorf("after a restart: %+v, writes %x", r, f.writes[n:])
	}
}

func TestSetupLeavesTheBridgesOpen(t *testing.T) {
	f := newFake()
	cfg := f.config()
	cfg.Open = true
	r := hostlink.Setup(cfg)
	if f.regs[scu84] != 0x00fff000 || f.regs[scu00] != 0 {
		t.Errorf("SCU84 = %#x, SCU00 = %d", f.regs[scu84], f.regs[scu00])
	}
	if slices.Contains(f.writes, hicrb) || slices.Contains(f.writes, scu2c) {
		t.Errorf("writes %x", f.writes)
	}
	if out := logged(r); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "BRIDGES ARE OPEN") {
		t.Errorf("log %q", out)
	}
}

func TestSetupReportsFailures(t *testing.T) {
	f := newFake()
	f.stuck[hicrb], f.stuck[scu84] = true, true
	r := hostlink.Setup(f.config())
	if !errors.Is(r.Bridges, hostbridge.ErrOpen) || !errors.Is(r.Pins, hostlink.ErrPins) {
		t.Errorf("Setup = %+v", r)
	}
	if f.regs[scu2c] != 0x03e00401 || f.regs[scu00] != 0 {
		t.Errorf("SCU2C = %#x, SCU00 = %d: the rest has to be done", f.regs[scu2c], f.regs[scu00])
	}
	if out := logged(r); strings.Count(out, "level=ERROR") != 2 || !strings.Contains(out, "HICRB") {
		t.Errorf("log %q", out)
	}
}
