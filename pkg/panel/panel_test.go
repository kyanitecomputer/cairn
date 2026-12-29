// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package panel_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/panel"
)

var errBroken = errors.New("broken")

// front is a panel and the way to its host.
type front struct {
	mu       sync.Mutex
	held     map[bmcdev.Button]bool
	taken    bool
	sick     error // what Healthy returns
	readErr  error
	takeErr  error
	backErrs int // so many calls of PassOn fail
	answer   error
	asked    []bmcdev.PowerAction
	changes  []bool
}

func (f *front) with(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *front) Held(b bmcdev.Button) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held[b], f.readErr
}

func (f *front) TakeOver() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, held := range f.held {
		if held {
			return panel.ErrHeld
		}
	}
	err := errors.Join(f.takeErr, f.readErr)
	f.taken = err == nil
	return err
}

func (f *front) PassOn() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.backErrs > 0 {
		f.backErrs--
		return errBroken
	}
	f.taken = false
	return nil
}

func (f *front) RequestPower(_ context.Context, r bmcdev.PowerRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Source != bmcdev.SourcePanel {
		return fmt.Errorf("source %q", r.Source)
	}
	f.asked = append(f.asked, r.Action)
	return f.answer
}

// rig is a running service.
type rig struct {
	*panel.Service
	*front
	t    *testing.T
	log  bytes.Buffer
	stop func()
}

func run(t *testing.T, f *front, test func(r *rig)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		f.held = make(map[bmcdev.Button]bool)
		r := &rig{front: f, t: t}
		s, err := panel.New(panel.Config{
			Lines: f, Host: f, Log: slog.New(slog.NewTextHandler(&r.log, nil)),
			Buttons: []bmcdev.Button{bmcdev.PowerButton, bmcdev.ResetButton, bmcdev.NMIButton},
			Healthy: func() (err error) { f.with(func() { err = f.sick }); return err },
			Changed: func(on bool) { f.with(func() { f.changes = append(f.changes, on) }) },
		})
		if err != nil {
			t.Fatal(err)
		}
		r.Service = s
		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() { _ = s.Run(ctx); close(ended) }()
		r.stop = func() { cancel(); <-ended }
		test(r)
		r.stop()
		if f.taken {
			t.Error("the buttons were not given back at the end")
		}
	})
}

func (r *rig) after(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func (r *rig) expect(taken bool) {
	r.t.Helper()
	r.with(func() {
		if r.taken != taken {
			r.t.Errorf("taken over = %v, want %v\n%s", r.taken, taken, r.log.String())
		}
	})
}

// tap holds a button for d.
func (r *rig) tap(b bmcdev.Button, d time.Duration) {
	r.with(func() { r.held[b] = true })
	r.after(d)
	r.with(func() { r.held[b] = false })
	r.after(100 * time.Millisecond)
}

func TestTakesOverOnceHealthy(t *testing.T) {
	run(t, &front{sick: errBroken}, func(r *rig) {
		r.after(20 * time.Second)
		r.expect(false)
		if r.log.Len() != 0 {
			t.Errorf("a slow start was logged: %s", r.log.String())
		}
		r.with(func() { r.sick = nil })
		r.after(9 * time.Second)
		r.expect(false)
		r.after(2 * time.Second)
		r.expect(true)
		if !slices.Equal(r.changes, []bool{true}) {
			t.Errorf("changes = %v", r.changes)
		}
	})
}

func TestWaitsForTheFinger(t *testing.T) {
	run(t, &front{}, func(r *rig) {
		r.with(func() { r.held[bmcdev.ResetButton] = true })
		r.after(15 * time.Second)
		r.expect(false)
		r.with(func() { r.held[bmcdev.ResetButton] = false })
		r.after(100 * time.Millisecond)
		r.expect(true)
		if len(r.asked) != 0 {
			t.Errorf("asked for %v", r.asked)
		}
	})
}

func TestPressIsOneRequest(t *testing.T) {
	run(t, &front{answer: bmcdev.ErrPanelLocked}, func(r *rig) {
		r.tap(bmcdev.PowerButton, time.Second) // passed on
		r.after(11 * time.Second)
		r.tap(bmcdev.PowerButton, 5*time.Second)
		r.tap(bmcdev.ResetButton, 50*time.Millisecond)
		r.tap(bmcdev.NMIButton, 50*time.Millisecond)
		r.tap(bmcdev.PowerButton, time.Millisecond) // a spike
		if want := []bmcdev.PowerAction{bmcdev.ActionPush, bmcdev.ActionReset, bmcdev.ActionNMI}; !slices.Equal(r.asked, want) {
			t.Errorf("asked for %v, want %v", r.asked, want)
		}
		r.expect(true) // A refusal is an answer.
	})
}

// TestGivesBack has everything that ends the handling of the buttons.
func TestGivesBack(t *testing.T) {
	for name, fail := range map[string]func(r *rig){
		"unhealthy": func(r *rig) { r.with(func() { r.sick = errBroken }) },
		"no input":  func(r *rig) { r.with(func() { r.readErr = errBroken }) },
		"no answer to a press": func(r *rig) {
			r.with(func() { r.answer, r.held[bmcdev.PowerButton] = errBroken, true })
		},
		"a slow panel": func(r *rig) { r.with(func() { r.sick, r.backErrs = errBroken, 3 }) },
	} {
		t.Run(name, func(t *testing.T) {
			run(t, &front{}, func(r *rig) {
				r.after(11 * time.Second)
				r.expect(true)
				fail(r)
				r.after(100 * time.Millisecond)
				r.expect(false)
				r.after(time.Minute)
				if n := strings.Count(r.log.String(), "works without the BMC"); n == 0 || n > 2 {
					t.Errorf("logged %d times:\n%s", n, r.log.String())
				}
				r.with(func() {
					r.sick, r.readErr, r.answer = nil, nil, nil
					clear(r.held)
				})
				r.after(11 * time.Second)
				r.expect(true)
				if !slices.Equal(r.changes, []bool{true, false, true}) {
					t.Errorf("changes = %v", r.changes)
				}
			})
		})
	}
}

func TestStopIsForGood(t *testing.T) {
	run(t, &front{}, func(r *rig) {
		r.after(11 * time.Second)
		if err := r.Stop(r.t.Context()); err != nil {
			t.Fatal(err)
		}
		r.expect(false)
		r.after(time.Minute)
		r.expect(false)
	})
}

func TestTriesAtTheEnd(t *testing.T) {
	run(t, &front{}, func(r *rig) {
		r.after(11 * time.Second)
		r.with(func() { r.backErrs = 5 })
	})
}

func TestBrokenTakeOver(t *testing.T) {
	run(t, &front{takeErr: errBroken}, func(r *rig) {
		r.after(time.Minute)
		r.expect(false)
		if !strings.Contains(r.log.String(), "take the buttons over: broken") {
			t.Errorf("log: %s", r.log.String())
		}
	})
}

func TestConfig(t *testing.T) {
	if _, err := panel.New(panel.Config{}); !errors.Is(err, panel.ErrConfig) {
		t.Errorf("New = %v", err)
	}
}
