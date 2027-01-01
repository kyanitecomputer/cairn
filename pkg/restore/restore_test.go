// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package restore_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/restore"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

const (
	unknown = v1.PowerState_POWER_STATE_UNSPECIFIED
	on      = v1.PowerState_POWER_STATE_ON
	off     = v1.PowerState_POWER_STATE_OFF
)

// host is a host and what is kept of it.
type host struct {
	mu     sync.Mutex
	state  v1.PowerState
	refuse error
	asked  []time.Duration // when, since the start
	start  time.Time
	wasOn  bool
	writes int
	full   error
}

func (h *host) set(s v1.PowerState) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state = s
}

// written is how often the state was kept.
func (h *host) written() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.writes
}

func (h *host) Host() *v1.HostState {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.state == unknown {
		return nil
	}
	return &v1.HostState{PowerState: h.state}
}

func (h *host) RequestPower(_ context.Context, r bmcdev.PowerRequest) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.Action != bmcdev.ActionOn || r.Actor == "" {
		panic(r)
	}
	h.asked = append(h.asked, time.Since(h.start).Round(time.Second))
	if h.refuse == nil {
		h.state = on
	}
	return h.refuse
}

func (h *host) WasOn() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.wasOn
}

func (h *host) KeepOn(on bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.writes++
	if h.full == nil {
		h.wasOn = on
	}
	return h.full
}

func run(t *testing.T, h *host, cfg restore.Config, test func(after func(time.Duration), log *bytes.Buffer)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		h.start = time.Now()
		cfg.Host, cfg.Memory, cfg.Log = h, h, slog.New(slog.NewTextHandler(&log, nil))
		s, err := restore.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { _ = s.Run(ctx); close(done) }()
		test(func(d time.Duration) { time.Sleep(d); synctest.Wait() }, &log)
		cancel()
		<-done
	})
}

func policy(p restore.Policy) func() restore.Policy { return func() restore.Policy { return p } }

func TestPolicy(t *testing.T) {
	for _, tt := range []struct {
		name        string
		policy      restore.Policy
		lost, wasOn bool
		host        v1.PowerState
		asked       bool
	}{
		{"off stays off", restore.StayOff, true, true, off, false},
		{"always on", restore.SwitchOn, true, false, off, true},
		{"on before", restore.AsBefore, true, true, off, true},
		{"off before", restore.AsBefore, true, false, off, false},
		{"only the BMC restarted", restore.SwitchOn, false, true, off, false},
		{"its firmware was faster", restore.SwitchOn, true, true, on, false},
		{"nobody knows", restore.SwitchOn, true, true, unknown, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := &host{state: tt.host, wasOn: tt.wasOn}
			run(t, h, restore.Config{Lost: tt.lost, Policy: policy(tt.policy)}, func(after func(time.Duration), _ *bytes.Buffer) {
				after(time.Hour)
				if got := len(h.asked) == 1; got != tt.asked || len(h.asked) > 1 {
					t.Errorf("asked at %v, want %v", h.asked, tt.asked)
				}
				if tt.asked && h.asked[0] != 11*time.Second {
					t.Errorf("asked after %v", h.asked[0])
				}
				if h.state != unknown && h.WasOn() != (h.state == on) {
					t.Errorf("kept %v for a host that is %v", h.WasOn(), h.state)
				}
			})
		})
	}
}

func TestDelay(t *testing.T) {
	seen := map[time.Duration]bool{}
	for range 20 {
		h := &host{state: off}
		run(t, h, restore.Config{Lost: true, Policy: policy(restore.SwitchOn), Delay: func() time.Duration { return time.Minute }},
			func(after func(time.Duration), log *bytes.Buffer) {
				after(10 * time.Minute)
				if len(h.asked) != 1 || h.asked[0] < 70*time.Second || h.asked[0] > 132*time.Second {
					t.Fatalf("asked at %v", h.asked)
				}
				seen[h.asked[0]] = true
				if !strings.Contains(log.String(), "switching the host on in 1m") && !strings.Contains(log.String(), "on in 2m0s") {
					t.Errorf("log: %s", log)
				}
			})
	}
	if len(seen) < 3 {
		t.Errorf("all machines start at the same time: %v", seen)
	}
}

// TestSomebodyElse: whoever switches the host meanwhile decides.
func TestSomebodyElse(t *testing.T) {
	h := &host{state: off}
	run(t, h, restore.Config{Lost: true, Policy: policy(restore.SwitchOn), Delay: func() time.Duration { return time.Minute }},
		func(after func(time.Duration), _ *bytes.Buffer) {
			after(30 * time.Second)
			h.set(on)
			after(5 * time.Second)
			h.set(off)
			after(time.Hour)
			if len(h.asked) != 0 {
				t.Errorf("asked at %v", h.asked)
			}
		})
}

// TestRefused gives up after a while, and keeps that the host was on for the next
// power loss.
func TestRefused(t *testing.T) {
	h := &host{state: off, wasOn: true, refuse: bmcdev.ErrPowerBusy}
	run(t, h, restore.Config{Lost: true, Policy: policy(restore.AsBefore)}, func(after func(time.Duration), log *bytes.Buffer) {
		after(time.Hour)
		if len(h.asked) != 5 || !h.WasOn() {
			t.Errorf("asked at %v, kept %v", h.asked, h.WasOn())
		}
		if strings.Count(log.String(), "the host stays off after the power loss") != 1 {
			t.Errorf("log: %s", log)
		}
	})
}

func TestFlappingIsNotWritten(t *testing.T) {
	h := &host{state: on}
	run(t, h, restore.Config{Policy: policy(restore.StayOff)}, func(after func(time.Duration), _ *bytes.Buffer) {
		for range 100 {
			after(5 * time.Second)
			h.set(off)
			after(5 * time.Second)
			h.set(on)
		}
		if h.written() != 0 {
			t.Errorf("%d writes", h.written())
		}
		after(time.Hour)
		h.set(off)
		after(time.Hour)
		if h.written() != 2 || h.WasOn() {
			t.Errorf("%d writes, kept %v", h.written(), h.WasOn())
		}
	})
}

func TestFullMemory(t *testing.T) {
	h := &host{state: on, full: errors.New("full")}
	run(t, h, restore.Config{Policy: policy(restore.StayOff)}, func(after func(time.Duration), log *bytes.Buffer) {
		after(time.Minute)
		if h.written() < 2 || h.written() > 6 || strings.Count(log.String(), "not kept") != 1 {
			t.Errorf("%d writes, log: %s", h.written(), log)
		}
		h.mu.Lock()
		h.full = nil
		h.mu.Unlock()
		after(time.Minute)
		if !h.WasOn() {
			t.Error("not kept once there is room")
		}
	})
}

func TestConfig(t *testing.T) {
	if _, err := restore.New(restore.Config{}); !errors.Is(err, restore.ErrConfig) {
		t.Errorf("New = %v", err)
	}
}
