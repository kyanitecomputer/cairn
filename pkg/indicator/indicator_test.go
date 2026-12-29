// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package indicator_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/indicator"
)

var errBroken = errors.New("broken")

// front is a set of LEDs. The tests change it with set.
type front struct {
	mu      sync.Mutex
	lit     map[indicator.LED]bool
	sets    map[indicator.LED]int
	held    bool
	err     error
	state   indicator.State
	stuck   bool
	pulse   uint64
	changes []bool
}

func (f *front) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

// is reports whether an LED is lit.
func (f *front) is(led indicator.LED) (lit bool) {
	f.set(func() { lit = f.lit[led] })
	return lit
}

// count is how often an LED was set.
func (f *front) count(led indicator.LED) (n int) {
	f.set(func() { n = f.sets[led] })
	return n
}

func (f *front) Set(led indicator.LED, lit bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.lit[led] = lit
	f.sets[led]++
	return nil
}

func (f *front) Held() (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held, f.err
}

func run(t *testing.T, test func(f *front, s *indicator.Service, log *bytes.Buffer)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		f := &front{lit: map[indicator.LED]bool{}, sets: map[indicator.LED]int{}}
		var log bytes.Buffer
		s, err := indicator.New(indicator.Config{
			Driver: f, Log: slog.New(slog.NewTextHandler(&log, nil)),
			State:   func() (st indicator.State) { f.set(func() { st = f.state }); return st },
			Changed: func(on bool) { f.set(func() { f.changes = append(f.changes, on) }) },
			Pulse: func() uint64 {
				f.mu.Lock()
				defer f.mu.Unlock()
				if !f.stuck {
					f.pulse++
				}
				return f.pulse
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { _ = s.Run(ctx); close(done) }()
		after(time.Millisecond) // between two rounds from now on
		test(f, s, &log)
		cancel()
		<-done
	})
}

func after(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func TestShowsTheState(t *testing.T) {
	run(t, func(f *front, _ *indicator.Service, _ *bytes.Buffer) {
		for _, tt := range []struct {
			state        indicator.State
			power, fault bool
			blinks       bool
		}{
			{indicator.State{}, false, false, false},
			{indicator.State{HostOn: true}, true, false, false},
			{indicator.State{Worst: indicator.Warning}, false, true, false},
			{indicator.State{Worst: indicator.Critical}, false, true, true},
		} {
			f.set(func() { f.state = tt.state })
			after(4 * time.Second) // four times on and off, so a blinking LED is lit now
			if f.is(indicator.Power) != tt.power || f.is(indicator.Fault) != tt.fault {
				t.Errorf("%+v: power %v, fault %v", tt.state, f.is(indicator.Power), f.is(indicator.Fault))
			}
			n := f.count(indicator.Fault)
			after(2 * time.Second)
			if got := f.count(indicator.Fault) - n; got != 0 && !tt.blinks || got != 4 && tt.blinks {
				t.Errorf("%+v: the fault LED changed %d times in 2 s", tt.state, got)
			}
			after(2 * time.Second)
		}
	})
}

func TestHeartbeatStopsWithThePulse(t *testing.T) {
	run(t, func(f *front, _ *indicator.Service, _ *bytes.Buffer) {
		after(10 * time.Second)
		if n := f.count(indicator.Heartbeat); n != 21 {
			t.Errorf("the heartbeat changed %d times in 10 s", n)
		}
		f.set(func() { f.stuck = true })
		after(6 * time.Second)
		n := f.count(indicator.Heartbeat)
		after(time.Minute)
		if f.count(indicator.Heartbeat) != n {
			t.Error("the heartbeat goes on without a pulse")
		}
		f.set(func() { f.stuck = false })
		after(2 * time.Second)
		if f.count(indicator.Heartbeat) == n {
			t.Error("the heartbeat does not come back")
		}
	})
}

func TestLocation(t *testing.T) {
	run(t, func(f *front, s *indicator.Service, log *bytes.Buffer) {
		press := func(d time.Duration) {
			f.set(func() { f.held = true })
			after(d)
			f.set(func() { f.held = false })
			after(200 * time.Millisecond)
		}
		press(5 * time.Second)
		if !s.Location() || !f.is(indicator.Location) {
			t.Error("the button does not light the LED")
		}
		press(100 * time.Millisecond)
		if s.Location() || f.is(indicator.Location) {
			t.Error("the button does not turn the LED off")
		}
		press(40 * time.Millisecond) // a spike, seen once
		s.SetLocation(true, "admin", "redfish")
		s.SetLocation(true, "admin", "redfish")
		after(100 * time.Millisecond)
		if !f.is(indicator.Location) || !slices.Equal(f.changes, []bool{true, false, true}) {
			t.Errorf("changes %v", f.changes)
		}
		for _, want := range []string{"the location LED is on (the button)", "the location LED is off (the button)", "the location LED is on (admin, redfish)"} {
			if strings.Count(log.String(), want) != 1 {
				t.Errorf("not once in the log: %s\n%s", want, log.String())
			}
		}
	})
}

func TestButtonHeldFromTheStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &front{lit: map[indicator.LED]bool{}, sets: map[indicator.LED]int{}, held: true}
		s, err := indicator.New(indicator.Config{Driver: f, State: func() indicator.State { return indicator.State{} }, Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		_ = s.Run(ctx)
		if s.Location() {
			t.Error("a button that nobody let go of lit the LED")
		}
	})
}

func TestBrokenLEDs(t *testing.T) {
	run(t, func(f *front, _ *indicator.Service, log *bytes.Buffer) {
		after(200 * time.Millisecond)
		f.set(func() { f.err, f.state.HostOn = errBroken, true })
		after(10 * time.Second)
		if n := strings.Count(log.String(), "the LEDs do not work"); n != 1 {
			t.Errorf("logged %d times:\n%s", n, log.String())
		}
		f.set(func() { f.err = nil })
		after(100 * time.Millisecond)
		if !f.is(indicator.Power) {
			t.Error("the LED did not come back")
		}
	})
}

func TestConfig(t *testing.T) {
	if _, err := indicator.New(indicator.Config{}); !errors.Is(err, indicator.ErrConfig) {
		t.Errorf("New = %v", err)
	}
}
