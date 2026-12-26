// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package sensors_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/aspeed-go/hal/adc"
	"src.kyanite.computer/aspeed-go/hal/pwmtach"
	"src.kyanite.computer/aspeed-go/hal/scu"
	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/sensor"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/chassis"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sensors"
)

const (
	scu00 = 0x1e6e2000
	scu04 = 0x1e6e2004
	scu88 = 0x1e6e2088
	adc00 = 0x1e6e9000
	ptcr  = 0x1e786000
)

// board is the SCU, the ADC and the tachometers of a board at work. A write to
// anything but the engines and their resets is in strays.
type board struct {
	t      *testing.T
	mu     sync.Mutex
	regs   map[uint32]uint32
	steps  [16]uint32
	count  uint32 // tachometer clocks between two pulses, 0 for a fan at rest
	host   bmcdev.PowerState
	deaf   bool // the ADC does not start
	strays []uint32
}

func newBoard(t *testing.T) *board {
	return &board{
		t: t, count: 27397, host: bmcdev.PowerOn,
		regs: map[uint32]uint32{
			scu04: 0xf7cfe6d8, scu88: 0xc3000000,
			0x1e6e2024: 0x93000400, 0x1e6e2008: 7 << 23,
		},
		steps: [16]uint32{0: 739, 1: 779, 2: 764, 4: 500, 6: 514, 7: 514, 8: 686, 10: 764, 12: 735, 13: 735, 14: 764, 15: 779},
	}
}

func (b *board) Read(addr uint32) uint32 {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case addr == adc00 && !b.deaf:
		return b.regs[addr]&^(1<<5) | 1<<8
	case addr == adc00+0xc4:
		return 0x200 << 16
	case addr >= adc00+0x10 && addr < adc00+0x30:
		n := (addr - adc00 - 0x10) / 2
		return b.steps[n] | b.steps[n+1]<<16
	case addr == ptcr+0x2c && b.count != 0:
		return 1<<31 | b.count
	}
	return b.regs[addr]
}

func (b *board) Write(addr, val uint32) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if addr != scu00 && addr != scu04 && addr&^0xff != adc00 && addr&^0xff != ptcr {
		b.strays = append(b.strays, addr)
	}
	b.regs[addr] = val
}

func (b *board) power() bmcdev.PowerState {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.host
}

func (b *board) change(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f()
}

func (b *board) start() (func() map[string]sensor.Reading, *bytes.Buffer) {
	b.t.Helper()
	return b.startWith(b.power)
}

func (b *board) startWith(host func() bmcdev.PowerState) (func() map[string]sensor.Reading, *bytes.Buffer) {
	b.t.Helper()
	log := &bytes.Buffer{}
	cfg := sensors.DefaultConfig()
	unit := scu.Unit{Registers: b}
	cfg.ADC.SCU, cfg.ADC.Registers = unit, b
	cfg.Tach.SCU, cfg.Tach.Registers = unit, b
	cfg.Log = slog.New(slog.NewTextHandler(log, nil))
	cfg.Host = host
	s, err := sensors.New(cfg)
	if err != nil {
		b.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(b.t.Context())
	var wg sync.WaitGroup
	for _, run := range []func(context.Context) error{s.RunRails, s.RunFans} {
		wg.Go(func() { _ = run(ctx) })
	}
	b.t.Cleanup(func() {
		cancel()
		wg.Wait()
		if len(b.strays) != 0 {
			b.t.Errorf("writes to %x", b.strays)
		}
	})
	return func() map[string]sensor.Reading {
		time.Sleep(10 * time.Second)
		synctest.Wait()
		out := map[string]sensor.Reading{}
		for _, r := range s.Readings() {
			out[r.Sensor.ID] = r
		}
		return out
	}, log
}

func TestBoardAtWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		read, log := newBoard(t).start()
		got := read()
		for id, want := range map[string]float64{
			"P_V12S": 12, "P_V5S": 5, "P_3V3S": 3.3, "P_VSOC_DUAL": 0.875, "P_VCORE": 0.9, "P_VSOC": 0.9,
			"P_VDDQA": 1.2, "P_VPPA": 2.5, "P_1V8A": 1.8, "P_1V8S": 1.8, "P_3V3A": 3.3, "P_V5A": 5, "CPU_FAN": 6570,
		} {
			r, ok := got[id]
			state := sensor.OK
			if id == "P_VSOC_DUAL" {
				state = sensor.NotJudged
			}
			if !ok || math.Abs(r.Value-want) > want/100 || r.State != state {
				t.Errorf("%s: %s, want %v and %s", id, r, want, state)
			}
		}
		if len(got) != 13 {
			t.Errorf("%d sensors, want 13", len(got))
		}
		if strings.Contains(log.String(), "WARN") || strings.Contains(log.String(), "ERROR") {
			t.Errorf("log %q", log)
		}
	})
}

// TestHostOff has only the standby rails up, and the fan at rest.
func TestHostOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard(t)
		b.host, b.count = bmcdev.PowerOff, 0
		for _, n := range []int{0, 1, 2, 4, 6, 7, 8, 10, 13} {
			b.steps[n] = 0
		}
		read, log := b.start()
		for id, r := range read() {
			want := sensor.NotJudged
			if id == "P_1V8A" || id == "P_3V3A" || id == "P_V5A" {
				want = sensor.OK
			}
			if r.State != want {
				t.Errorf("%s, want %s", r, want)
			}
		}
		if strings.Contains(log.String(), "WARN") || strings.Contains(log.String(), "ERROR") {
			t.Errorf("log %q", log)
		}
	})
}

// powerGood is the input of the chassis driver.
type powerGood struct{ b *board }

func (p powerGood) IsHigh() (bool, error) { return p.b.power() == bmcdev.PowerOn, nil }

// TestPowerEdges switches the host off and on at many points between two
// measurements. The rails follow at once and the chassis driver later, and none
// of it is a fault.
func TestPowerEdges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard(t)
		on, off := b.steps, b.steps
		for _, n := range []int{0, 1, 2, 4, 6, 7, 8, 10, 13} {
			off[n] = 0
		}
		cfg := chassis.DefaultConfig()
		cfg.PowerGood, cfg.Log = powerGood{b}, slog.New(slog.DiscardHandler)
		driver, err := chassis.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- driver.Run(ctx) }()
		defer func() { cancel(); <-done }()

		read, log := b.startWith(driver.Power)
		for i := range 200 {
			phase := time.Duration(i) * 7 * time.Millisecond
			time.Sleep(phase)
			b.change(func() { b.steps, b.count, b.host = off, 0, bmcdev.PowerOff })
			if r := read()["P_V12S"]; r.State != sensor.NotJudged {
				t.Errorf("phase %v, off: %s", phase, r)
			}
			time.Sleep(phase)
			b.change(func() { b.steps, b.count, b.host = on, 27397, bmcdev.PowerOn })
			if r := read()["P_V12S"]; r.State != sensor.OK {
				t.Errorf("phase %v, on: %s", phase, r)
			}
		}
		if n := strings.Count(log.String(), "level=ERROR") + strings.Count(log.String(), "level=WARN"); n != 0 {
			t.Errorf("%d false alarms, the log starts with: %.400s", n, log)
		}

		b.change(func() { b.steps[0] = 0 })
		if r := read()["P_V12S"]; r.State != sensor.Critical || strings.Count(log.String(), "level=ERROR") != 1 {
			t.Errorf("a rail that fails while the host is on: %s", r)
		}
	})
}

func TestFanStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard(t)
		read, log := b.start()
		read()
		b.change(func() { b.count = 0 })
		if r := read()["CPU_FAN"]; r.State != sensor.Critical || r.Value != 0 {
			t.Errorf("a fan that stopped: %s", r)
		}
		if r := read()["P_V12S"]; r.State != sensor.OK || time.Since(r.Time) > time.Second {
			t.Errorf("the rails wait for the fan: %s, %v old", r, time.Since(r.Time))
		}
		if !strings.Contains(log.String(), `level=ERROR msg="CPU_FAN 0 rpm: critical"`) {
			t.Errorf("log %q", log)
		}
	})
}

// TestEnginesFail checks that a board without working engines boots and tells
// why it has no values.
func TestEnginesFail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard(t)
		b.regs[scu88] |= 1
		b.deaf = true
		read, log := b.start()
		got := read()
		if r := got["CPU_FAN"]; r.State != sensor.Unavailable || !errors.Is(r.Err, pwmtach.ErrPWMPins) {
			t.Errorf("%s, want ErrPWMPins", r)
		}
		if r := got["P_V12S"]; r.State != sensor.Unavailable || !errors.Is(r.Err, adc.ErrTimeout) {
			t.Errorf("%s, want ErrTimeout", r)
		}
		if len(got) != 13 || strings.Count(log.String(), "level=ERROR") != 2 {
			t.Errorf("%d sensors, log %q", len(got), log)
		}
	})
}

func TestConfig(t *testing.T) {
	if _, err := sensors.New(sensors.DefaultConfig()); !errors.Is(err, sensor.ErrConfig) {
		t.Errorf("New without a host = %v, want ErrConfig", err)
	}
}
