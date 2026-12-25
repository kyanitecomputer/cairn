// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/aspeed-go/hal/scu"
)

type scuWrite struct {
	at       time.Duration
	off, val uint32
}

// fakeSCU ignores writes while it is locked.
type fakeSCU struct {
	mu     sync.Mutex
	start  time.Time
	regs   map[uint32]uint32
	open   bool
	dead   bool
	writes []scuWrite
}

func newFakeSCU() *fakeSCU {
	return &fakeSCU{start: time.Now(), regs: map[uint32]uint32{0x04: 0xf7cffedc, 0x0c: 0xfff30000}}
}

func (f *fakeSCU) unit() scu.Unit { return scu.Unit{Registers: f} }

func (f *fakeSCU) Read(addr uint32) uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	if addr == scu.AST2500Base {
		if f.open {
			return 1
		}
		return 0
	}
	return f.regs[addr-scu.AST2500Base]
}

func (f *fakeSCU) Write(addr, val uint32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	off := addr - scu.AST2500Base
	if off == 0 {
		f.open = val == 0x1688a8a8
		return
	}
	f.writes = append(f.writes, scuWrite{time.Since(f.start), off, val})
	if f.open && !f.dead {
		f.regs[off] = val
	}
}

func TestEnableMAC(t *testing.T) {
	for _, tt := range []struct {
		index int
		want  []scuWrite
	}{
		{1, []scuWrite{
			{0, 0x04, 0xf7cffedc},
			{100 * time.Microsecond, 0x0c, 0xffe30000},
			{10100 * time.Microsecond, 0x04, 0xf7cff6dc},
		}},
		{2, []scuWrite{
			{0, 0x04, 0xf7cffedc},
			{100 * time.Microsecond, 0x0c, 0xffd30000},
			{10100 * time.Microsecond, 0x04, 0xf7cfeedc},
		}},
	} {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeSCU()
			if err := enableMAC(f.unit(), tt.index); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.writes, tt.want) {
				t.Errorf("MAC%d: writes %+v, want %+v", tt.index, f.writes, tt.want)
			}
			if f.open {
				t.Error("the SCU stays open")
			}
		})
	}
}

// TestEnableMACSharesTheSCU has a driver release its own reset while MAC1
// waits for its clock: it neither waits nor loses the change, and finds the
// SCU locked.
func TestEnableMACSharesTheSCU(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const adc = 1 << 23
		f := newFakeSCU()
		var wg sync.WaitGroup
		for index := 1; index <= 2; index++ {
			wg.Go(func() {
				if err := enableMAC(f.unit(), index); err != nil {
					t.Error(err)
				}
			})
		}
		time.Sleep(macClockWait / 2)
		if f.Read(scu.AST2500Base) != 0 {
			t.Error("the SCU is open while the MACs wait")
		}
		before := time.Now()
		f.unit().ReleaseReset(adc)
		if took := time.Since(before); took != 0 {
			t.Errorf("another driver waited %v", took)
		}
		wg.Wait()
		if got, want := f.regs[0x04], uint32(0xf7cffedc&^(adc|1<<11|1<<12)); got != want {
			t.Errorf("SCU04 = %#x, want %#x", got, want)
		}
	})
}

func TestEnableMACFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSCU()
		if err := enableMAC(f.unit(), 3); !errors.Is(err, errNoMAC) || len(f.writes) != 0 {
			t.Errorf("MAC3: %v, writes %+v", err, f.writes)
		}
		f.dead = true
		if err := enableMAC(f.unit(), 1); !errors.Is(err, errMACOff) {
			t.Errorf("dead SCU: %v", err)
		}
	})
}
