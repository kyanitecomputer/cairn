// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/aspeed-go/hal/scu"
	"src.kyanite.computer/core/operator"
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

func (f *fakeSCU) mac2() Port {
	return Port{Name: "MAC2", Enable: func() error { return EnableMAC(f.unit(), 2) }}
}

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
			if err := EnableMAC(f.unit(), tt.index); err != nil {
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
				if err := EnableMAC(f.unit(), index); err != nil {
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
		if err := EnableMAC(f.unit(), 3); !errors.Is(err, errNoMAC) || len(f.writes) != 0 {
			t.Errorf("MAC3: %v, writes %+v", err, f.writes)
		}
		f.dead = true
		if err := EnableMAC(f.unit(), 1); !errors.Is(err, errMACOff) {
			t.Errorf("dead SCU: %v", err)
		}
	})
}

// TestMACStart has MAC2 stay off twice. It is tried again after a pause, the
// service runs once it is on, and a restart of the service does not reset it.
func TestMACStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSCU()
		f.dead = true
		begun, runs := 0, 0
		stopped := errors.New("stopped")
		run := func(context.Context) error {
			if f.Read(scu.AST2500Base+0x04)&resetMAC2 != 0 {
				t.Error("the service runs on a MAC that is off")
			}
			runs++
			return stopped
		}
		var l Linker
		m := macStart{
			port: f.mac2(), note: l.note, retryMin: time.Second, retryMax: 30 * time.Second,
			begin: func() error { begun++; return nil },
		}
		go func() {
			time.Sleep(2 * time.Second)
			if !strings.Contains(l.State().Err, "start MAC2: net: the MAC stays off") {
				t.Errorf("the link shows %q", l.State().Err)
			}
			f.mu.Lock()
			f.dead = false
			f.mu.Unlock()
		}()
		if err := m.serve(t.Context(), run); !errors.Is(err, stopped) {
			t.Errorf("first start: %v", err)
		}
		if n := len(f.writes); n != 3*3 || begun != 1 || runs != 1 || l.State().Err != "" {
			t.Errorf("%d writes, begun %d, runs %d, link %+v", n, begun, runs, l.State())
		}
		if err := m.serve(t.Context(), run); !errors.Is(err, stopped) {
			t.Errorf("second start: %v", err)
		}
		if n := len(f.writes); n != 3*3 || begun != 1 || runs != 2 {
			t.Errorf("after a restart: %d writes, begun %d, runs %d", n, begun, runs)
		}
	})
}

// TestMACStaysOff runs a port whose MAC never comes up under the supervisor
// with the limits of the operator, next to another service.
func TestMACStaysOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSCU()
		f.dead = true
		var l Linker
		m := macStart{port: f.mac2(), note: l.note, retryMin: time.Second, retryMax: 30 * time.Second}
		other := 0
		cfg := operator.DefaultConfig()
		cfg.Services = []operator.Service{
			operator.PermanentFunc("link", func(ctx context.Context) error {
				return m.serve(ctx, func(context.Context) error {
					t.Error("the service runs on a MAC that is off")
					return nil
				})
			}),
			operator.PermanentFunc("other", func(ctx context.Context) error {
				for sleep(ctx, time.Second) == nil {
					other++
				}
				return ctx.Err()
			}),
		}
		op, err := operator.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		if err := op.Run(ctx); ctx.Err() == nil {
			t.Fatalf("the supervisor gave up: %v", err)
		}
		if other < 3500 {
			t.Errorf("the other service ran %d s of an hour", other)
		}
		// 1, 2, 4, 8 and 16 s, then every 30 s.
		if tries := len(f.writes) / 3; tries < 115 || tries > 125 {
			t.Errorf("%d tries in an hour", tries)
		}
	})
}
