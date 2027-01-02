// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package sensors_test

import (
	"errors"
	"log/slog"
	"math"
	"sync"
	"testing"
	"testing/synctest"

	"src.kyanite.computer/aspeed-go/hal/adc"
	"src.kyanite.computer/aspeed-go/hal/pwmtach"
	"src.kyanite.computer/aspeed-go/hal/scu"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/control"
	"src.kyanite.computer/cairn/platform/ast2500/measure"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sensors"
	hali2c "src.kyanite.computer/embedded-go-hal/i2c"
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
	drive  func(*pwmtach.Controller) measure.Outputs
	deaf   bool // the ADC does not start
	strays []uint32
}

func newBoard(t *testing.T) *board {
	return &board{
		t: t, count: 27397,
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

// chip makes the board a platform, for the check of the table.
type chip struct {
	cairn.Platform
	*board
}

func (b *board) Measure(ds []control.Sensor, fans []control.Fan) (control.Driver, error) {
	unit := scu.Unit{Registers: b}
	cfg := measure.Config{ADC: adc.DefaultConfig(), Tach: pwmtach.DefaultConfig(), Sensors: ds, Fans: fans, Drive: b.drive, Log: slog.New(slog.DiscardHandler)}
	cfg.Bus = b.bus
	cfg.ADC.SCU, cfg.ADC.Registers = unit, b
	cfg.Tach.SCU, cfg.Tach.Registers = unit, b
	return measure.New(cfg)
}

// i2c is a bus with a temperature sensor at 0x4c.
type i2c [0x11]byte

func (p i2c) Transaction(addr uint16, ops []hali2c.Operation) error {
	if addr != 0x4c {
		return errors.New("NAK")
	}
	copy(ops[1].Read, p[ops[0].Write[0]:])
	return nil
}

func (b *board) bus(n uint32) (hali2c.Bus, error) {
	switch n {
	case 3:
		return i2c{0x01: 51, 0x10: 0x80}, nil
	case sensors.Channels()[0].Number:
		return i2c{31, 0x80}, nil
	}
	return nil, errors.New("no such bus")
}

// groups returns the table after the check that the BMC does at its start.
func groups(t *testing.T, b *board) []cairn.Control {
	t.Helper()
	cfg := cairn.Config{
		Board:    cairn.Board{ID: "test", Manufacturer: "test", Model: "test"},
		Platform: chip{board: b}, Control: sensors.Groups(),
	}
	if err := cfg.Normalize(); err != nil {
		t.Fatal(err)
	}
	return cfg.Control
}

func descriptions(g cairn.Control) (ds []control.Sensor) {
	for _, s := range g.Sensors {
		ds = append(ds, s.Sensor)
	}
	return ds
}

// TestBoardAtWork has the raw values of a board whose host runs.
func TestBoardAtWork(t *testing.T) {
	want := map[string]float64{
		"P_V12S": 12, "P_V5S": 5, "P_3V3S": 3.3, "P_VSOC_DUAL": 0.875, "P_VCORE": 0.9, "P_VSOC": 0.9,
		"P_VDDQA": 1.2, "P_VPPA": 2.5, "P_1V8A": 1.8, "P_1V8S": 1.8, "P_3V3A": 3.3, "P_V5A": 5, "CPU_FAN": 6570,
		"CPU0_TEMP": 51.5, "MB_TEMP1": 31.5,
	}
	synctest.Test(t, func(t *testing.T) {
		b := newBoard(t)
		for _, g := range groups(t, b) {
			hw, err := b.Measure(descriptions(g), g.Fans)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range g.Sensors {
				raw, err := hw.Read(s.Sensor)
				v := float64(s.Scale(raw)) / 1000
				if err != nil || math.Abs(v-want[s.Name]) > want[s.Name]/100 {
					t.Errorf("%s: %v, %v, want %v", s.Name, v, err, want[s.Name])
				}
				if l := s.Limits; l.LowerWarning != 0 && v < l.LowerWarning+l.Hysteresis || l.UpperWarning != 0 && v > l.UpperWarning-l.Hysteresis {
					t.Errorf("%s: %v is not well within %+v", s.Name, v, l)
				}
				delete(want, s.Name)
			}
		}
		if len(want) != 0 || len(b.strays) != 0 {
			t.Errorf("no sensors for %v, writes to %x", want, b.strays)
		}
	})
}

// TestRegulatorsAreOutOfReach: a wrong write to one can destroy the processor.
func TestRegulatorsAreOutOfReach(t *testing.T) {
	for _, c := range sensors.Channels() {
		if c.Bus == 5 && c.Addr == 0x71 && c.Channel != 0 {
			t.Errorf("channel %d has a number", c.Channel)
		}
	}
}

func TestEnginesFail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard(t)
		b.regs[scu88] |= 1
		b.deaf = true
		gs := groups(t, b)
		if _, err := b.Measure(descriptions(gs[0]), nil); !errors.Is(err, adc.ErrTimeout) {
			t.Errorf("rails: %v, want ErrTimeout", err)
		}
		if _, err := b.Measure(descriptions(gs[2]), gs[2].Fans); !errors.Is(err, pwmtach.ErrPWMPins) {
			t.Errorf("fans: %v, want ErrPWMPins", err)
		}
	})
}

// TestCurveWhileWarm: if the BMC dies the fan keeps its last duty, which has to do
// for the load at that moment.
func TestCurveWhileWarm(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := groups(t, newBoard(t))[2]
		f := g.Fans[0]
		for c := int32(60_000); c <= f.Critical; c += 500 {
			if d := f.Duty(c); d < 70 {
				t.Errorf("%d %% at %d", d, c)
			}
		}
		if d := f.Duty(20_000); d != 30 || f.MinDuty != 30 {
			t.Errorf("%d %% when cold, lowest %d %%", d, f.MinDuty)
		}
	})
}

// TestTheFanIsOnlyDrivenIfTheBoardSaysSo has both images.
func TestTheFanIsOnlyDrivenIfTheBoardSaysSo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard(t)
		g := groups(t, b)[2]
		hw, err := b.Measure(descriptions(g), g.Fans)
		if err != nil {
			t.Fatal(err)
		}
		if err := hw.SetDuty(0, 50); err == nil || !hw.(control.Holder).Held() || b.regs[scu88]&1 != 0 {
			t.Errorf("SetDuty = %v, SCU88 %#x", err, b.regs[scu88])
		}
		b.drive = measure.PWM
		if hw, err = b.Measure(descriptions(g), g.Fans); err != nil {
			t.Fatal(err)
		}
		if err := hw.SetDuty(0, 50); err != nil || hw.(control.Holder).Held() || b.regs[scu88]&0xff != 1 {
			t.Errorf("SetDuty = %v, SCU88 %#x", err, b.regs[scu88])
		}
		if err := hw.Release(0); err != nil || b.regs[scu88]&0xff != 0 {
			t.Errorf("Release = %v, SCU88 %#x", err, b.regs[scu88])
		}
	})
}
