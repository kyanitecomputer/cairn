// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package control

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var errBroken = errors.New("broken on purpose")

// board has one processor, one fan and one supply rail.
type board struct {
	mu          sync.Mutex
	on          bool
	temperature int32 // thousandths of a degree
	stuck       bool  // the fan
	readErr     error
	pwmErr      error
	releaseErr  error
	hang        chan struct{} // reading waits for it
	duty        int           // 0 is released
	releases    int
	reads       int
}

func newBoard() *board { return &board{on: true, temperature: 40_000} }

func (b *board) Read(s Sensor) (int32, error) {
	b.mu.Lock()
	hang := b.hang
	b.mu.Unlock()
	if hang != nil {
		<-hang
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reads++
	switch s.Kind {
	case SBTSI:
		return b.temperature, b.readErr
	case Tach:
		if b.stuck || !b.on {
			return 0, nil
		}
		if b.duty == 0 {
			return 5000, nil
		}
		return int32(b.duty) * 50, nil
	}
	return 739, nil
}

func (b *board) SetDuty(_ uint32, percent int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pwmErr != nil {
		return b.pwmErr
	}
	b.duty = percent
	return nil
}

func (b *board) Release(uint32) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.releaseErr != nil {
		return b.releaseErr
	}
	b.duty = 0
	b.releases++
	return nil
}

func (b *board) set(f func(*board)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f(b)
}

func (b *board) hostOn() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.on
}

// speed returns the duty that the hardware has, 0 for a released fan.
func (b *board) speed() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.duty
}

func (b *board) config(t *testing.T) Config {
	return Config{
		HostOn: b.hostOn,
		Log:    slog.New(slog.NewTextHandler(t.Output(), nil)),
		Sensors: []Sensor{
			{Name: "12V", Kind: ADC, Channel: 0, Multiplier: 65, Divisor: 4},
			{Name: "CPU", Kind: SBTSI, Bus: 3, Address: 0x4c, HostOnly: true},
			{Name: "FAN_TACH", Kind: Tach, Channel: 0},
		},
		Fans: []Fan{{
			Name: "CPU_FAN", Tach: "FAN_TACH", Input: "CPU", MinDuty: 30, Critical: 93_000,
			Curve: []Point{{40_000, 30}, {75_000, 100}},
		}},
	}
}

// loops runs f against a loop on the main core and one on an auxiliary core:
// the board must not notice the difference.
func loops(t *testing.T, f func(t *testing.T, b *board, l Loop)) {
	run := func(name string, build func(t *testing.T, b *board) Loop) {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBoard()
				l := build(t, b)
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { done <- l.Run(ctx) }()
				f(t, b, l)
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Errorf("Run: %v", err)
				}
			})
		})
	}
	run("local", func(t *testing.T, b *board) Loop {
		l, err := NewLocal(b.config(t), b)
		if err != nil {
			t.Fatal(err)
		}
		return l
	})
	run("remote", func(t *testing.T, b *board) Loop {
		l, _ := newRemote(t, b)
		return l
	})
}

func newRemote(t *testing.T, b *board) (*Remote, *aux) {
	a := newAux(b)
	t.Cleanup(func() { _ = a.Stop() })
	r, err := NewRemote(b.config(t), a)
	if err != nil {
		t.Fatal(err)
	}
	return r, a
}

// status waits d and compares what the loop says about the fan, and what the
// hardware does.
func status(t *testing.T, b *board, l Loop, d time.Duration, reason Reason, duty int) {
	t.Helper()
	time.Sleep(d)
	synctest.Wait()
	got := l.Fans()[0]
	speed := b.speed()
	if speed == 0 {
		speed = 100
	}
	if got.Reason != reason || got.Duty != duty || speed != duty {
		t.Fatalf("fan is %q at %d %%, the hardware at %d %%, want %q at %d %%", got.Reason, got.Duty, speed, reason, duty)
	}
	if released := b.speed() == 0; released != (reason != 0) {
		t.Fatalf("PWM released: %t while %q", released, reason)
	}
}

func TestFollowsTheCurve(t *testing.T) {
	loops(t, func(t *testing.T, b *board, l Loop) {
		status(t, b, l, 5*time.Second, Starting, 100)
		status(t, b, l, 30*time.Second, 0, 30)
		// Up at once, down slowly.
		b.set(func(b *board) { b.temperature = 60_000 })
		status(t, b, l, 2500*time.Millisecond, 0, 70)
		b.set(func(b *board) { b.temperature = 20_000 })
		time.Sleep(4 * time.Second)
		if got := l.Fans()[0].Duty; got > 60 || got < 45 {
			t.Errorf("%d %% 4 s after the temperature fell", got)
		}
		status(t, b, l, 10*time.Second, 0, 30)

		r := l.Readings()
		if r[0].Name != "12V" || r[0].Value != 739*65/4 || r[0].Err != nil || time.Since(r[0].Time) > 2*time.Second {
			t.Errorf("12V = %+v", r[0])
		}
		if r[2].Value != 1500_000 {
			t.Errorf("tachometer = %+v", r[2])
		}
	})
}

func TestReleases(t *testing.T) {
	for _, c := range []struct {
		name   string
		reason Reason
		after  time.Duration
		break_ func(*board)
		mend   func(*board)
	}{
		{"no temperature", NoInput, 8 * time.Second, func(b *board) { b.readErr = errBroken }, func(b *board) { b.readErr = nil }},
		{"temperature of a dead sensor", NoInput, 3 * time.Second, func(b *board) { b.temperature = 0 }, func(b *board) { b.temperature = 40_000 }},
		{"critical", TooHot, 3 * time.Second, func(b *board) { b.temperature = 93_000 }, func(b *board) { b.temperature = 40_000 }},
		{"fan stuck", Stalled, 8 * time.Second, func(b *board) { b.stuck = true }, func(b *board) { b.stuck = false }},
		{
			"PWM broken", Hardware, 3 * time.Second, func(b *board) { b.pwmErr, b.temperature = errBroken, 60_000 },
			func(b *board) { b.pwmErr, b.temperature = nil, 40_000 },
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			loops(t, func(t *testing.T, b *board, l Loop) {
				status(t, b, l, 40*time.Second, 0, 30)
				b.set(c.break_)
				status(t, b, l, c.after, c.reason, 100)
				b.set(c.mend)
				status(t, b, l, 20*time.Second, c.reason, 100) // it could come back
				status(t, b, l, 40*time.Second, 0, 30)
			})
		})
	}
}

func TestOneBadReadingIsNoFault(t *testing.T) {
	loops(t, func(t *testing.T, b *board, l Loop) {
		status(t, b, l, 40*time.Second, 0, 30)
		b.set(func(b *board) { b.readErr = errBroken })
		status(t, b, l, 2*time.Second, 0, 30)
		b.set(func(b *board) { b.readErr = nil })
		status(t, b, l, 10*time.Second, 0, 30)
	})
}

func TestHostOff(t *testing.T) {
	loops(t, func(t *testing.T, b *board, l Loop) {
		status(t, b, l, 40*time.Second, 0, 30)
		b.set(func(b *board) { b.on = false })
		status(t, b, l, 2*time.Second, HostOff, 100)
		if r := l.Readings()[1]; r.Err == nil {
			t.Errorf("a temperature of a host that is off: %+v", r)
		}
		b.set(func(b *board) { b.on = true })
		status(t, b, l, 5*time.Second, Starting, 100)
		status(t, b, l, 30*time.Second, 0, 30)
	})
}

func TestHangReleasesTheFans(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard()
		l, err := NewLocal(b.config(t), b)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		go func() { _ = l.Run(ctx) }()
		status(t, b, l, 40*time.Second, 0, 30)
		hang := make(chan struct{})
		b.set(func(b *board) { b.hang, b.releaseErr = hang, errBroken })
		time.Sleep(12 * time.Second)
		if got := l.Fans()[0]; got.Duty != 30 || b.speed() != 30 {
			t.Fatalf("says %d %% while the fan cannot be released", got.Duty)
		}
		b.set(func(b *board) { b.releaseErr = nil })
		status(t, b, l, 2*time.Second, Hardware, 100)
		b.set(func(b *board) { b.hang, b.temperature = nil, 60_000 })
		close(hang)
		status(t, b, l, 2*time.Second, Hardware, 100)
		b.set(func(b *board) { b.temperature = 40_000 })
		status(t, b, l, 60*time.Second, 0, 30)

		// The supervisor may start the loop once more.
		cancel()
		synctest.Wait()
		if b.speed() != 0 {
			t.Fatal("the fan is still driven without a loop")
		}
		ctx, cancel = context.WithCancel(t.Context())
		go func() { _ = l.Run(ctx) }()
		status(t, b, l, time.Second, Starting, 100)
		status(t, b, l, 40*time.Second, 0, 30)
		cancel()
		synctest.Wait()
	})
}

func TestDuty(t *testing.T) {
	f := Fan{Curve: []Point{{40_000, 30}, {60_000, 70}, {75_000, 100}}}
	for _, c := range []struct {
		t    int32
		duty int
	}{{-5_000, 30}, {40_000, 30}, {40_001, 31}, {50_000, 50}, {60_000, 70}, {74_999, 100}, {75_000, 100}, {120_000, 100}} {
		if got := f.Duty(c.t); got != c.duty {
			t.Errorf("duty(%d) = %d, want %d", c.t, got, c.duty)
		}
	}
}

func TestNormalize(t *testing.T) {
	good := newBoard().config(t)
	if err := good.Normalize(); err != nil {
		t.Fatal(err)
	}
	for name, spoil := range map[string]func(*Config){
		"no host":       func(c *Config) { c.HostOn = nil },
		"no sensors":    func(c *Config) { c.Sensors = nil },
		"twice":         func(c *Config) { c.Sensors[0].Name = "CPU" },
		"kind":          func(c *Config) { c.Sensors[0].Kind = 0 },
		"interval":      func(c *Config) { c.Sensors[1].Interval = 4 * time.Second },
		"no tach":       func(c *Config) { c.Fans[0].Tach = "CPU" },
		"no input":      func(c *Config) { c.Fans[0].Input = "12V" },
		"no floor":      func(c *Config) { c.Fans[0].MinDuty = 0 },
		"no limit":      func(c *Config) { c.Fans[0].Critical = 0 },
		"no curve":      func(c *Config) { c.Fans[0].Curve = nil },
		"falling curve": func(c *Config) { c.Fans[0].Curve[1].Duty = 20 },
		"same PWM":      func(c *Config) { f := c.Fans[0]; f.Name = "B"; c.Fans = append(c.Fans, f) },
	} {
		c := newBoard().config(t)
		spoil(&c)
		if err := c.Normalize(); !errors.Is(err, ErrConfig) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestReasonStrings(t *testing.T) {
	for r := Reason(0); r <= Held; r++ {
		if s := fmt.Sprint(r); s == "" || strings.Contains(s, "unknown") {
			t.Errorf("reason %d is %q", r, s)
		}
	}
}

// heldBoard is a board whose fans may not be driven while held is set.
type heldBoard struct {
	*board
	held atomic.Bool
}

func (b *heldBoard) Held() bool { return b.held.Load() }

// TestHeld: the loop says what the curve asks for and never touches the PWM. A
// fault is still one.
func TestHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &heldBoard{board: newBoard()}
		b.held.Store(true)
		l, err := NewLocal(b.config(t), b)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- l.Run(ctx) }()
		defer func() { cancel(); <-done }()

		status(t, b.board, l, 15*time.Second, Held, 100)
		b.set(func(b *board) { b.temperature = 60_000 })
		status(t, b.board, l, 2*time.Second, Held, 100)
		if c := l.Fans()[0].Curve; c != 70 {
			t.Errorf("the curve asks for %d %%, want 70", c)
		}
		b.set(func(b *board) { b.readErr = errBroken })
		status(t, b.board, l, 10*time.Second, NoInput, 100)
		if c := l.Fans()[0].Curve; c != 0 {
			t.Errorf("the curve asks for %d %% without a temperature", c)
		}
		b.set(func(b *board) { b.readErr = nil })
		status(t, b.board, l, 40*time.Second, Held, 100)
		b.held.Store(false)
		status(t, b.board, l, 30*time.Second, 0, 70)
		b.held.Store(true)
		status(t, b.board, l, time.Second, Held, 100)
	})
}
