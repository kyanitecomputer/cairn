// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package bmcstate_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcstate"
)

var broken = bmcstate.Problem{Part: "store", Text: "kept in RAM only"}

func machine(t *testing.T, cfg bmcstate.Config) *bmcstate.Machine {
	t.Helper()
	cfg.Log = slog.New(slog.DiscardHandler)
	if cfg.Reset == nil {
		cfg.Reset = func(bmcstate.Reason) { t.Error("reset") }
	}
	m, err := bmcstate.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestTransitions(t *testing.T) {
	up := func(m *bmcstate.Machine) { m.Up("store"); m.Up("net") }
	raise := func(m *bmcstate.Machine) { m.Raise(broken) }
	restart := func(m *bmcstate.Machine) { _ = m.Restart(bmcstate.Reason{}) }
	var done func(error)
	update := func(m *bmcstate.Machine) { done, _ = m.Update() }
	finish := func(*bmcstate.Machine) { done(nil); done(nil) }
	type steps = []func(*bmcstate.Machine)

	tests := []struct {
		name     string
		do       steps
		want     bmcstate.State
		problems int
	}{
		{"nothing reported", nil, bmcstate.Starting, 0},
		{"one part missing", steps{func(m *bmcstate.Machine) { m.Up("net") }}, bmcstate.Starting, 0},
		{"a problem while starting", steps{raise}, bmcstate.Starting, 1},
		{"all up", steps{up}, bmcstate.Ready, 0},
		{"a problem counts as a report", steps{raise, func(m *bmcstate.Machine) { m.Up("net") }}, bmcstate.Degraded, 1},
		{"a part that does not exist", steps{up, func(m *bmcstate.Machine) { m.Up("other") }}, bmcstate.Ready, 0},
		{"a problem", steps{up, raise}, bmcstate.Degraded, 1},
		{"solved", steps{up, raise, func(m *bmcstate.Machine) { m.Clear("store") }}, bmcstate.Ready, 0},
		{"one of two solved", steps{up, raise, func(m *bmcstate.Machine) {
			m.Raise(bmcstate.Problem{Part: "net"})
			m.Clear("net")
		}}, bmcstate.Degraded, 1},
		{"updating", steps{up, update}, bmcstate.Updating, 0},
		{"a problem while updating", steps{up, update, raise}, bmcstate.Updating, 1},
		{"updated", steps{up, update, finish}, bmcstate.Ready, 0},
		{"updated with a problem", steps{up, raise, update, finish}, bmcstate.Degraded, 1},
		{"updated while starting", steps{update, finish}, bmcstate.Starting, 0},
		{"restart when ready", steps{up, restart}, bmcstate.Restarting, 0},
		{"restart when starting", steps{restart, up}, bmcstate.Restarting, 0},
		{"restart when degraded", steps{up, raise, restart, func(m *bmcstate.Machine) { m.Clear("store") }}, bmcstate.Restarting, 0},
		{"no restart while updating", steps{up, update, restart}, bmcstate.Updating, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var last bmcstate.Status
			m := machine(t, bmcstate.Config{
				Parts:   []string{"store", "net"},
				Changed: func(s bmcstate.Status) { last = s },
			})
			for _, do := range tt.do {
				do(m)
			}
			got := m.Status()
			if got.State != tt.want || len(got.Problems) != tt.problems {
				t.Errorf("status = %v with %v, want %v with %d problems", got.State, got.Problems, tt.want, tt.problems)
			}
			if tt.do != nil && last.State != got.State {
				t.Errorf("last published state = %v, want %v", last.State, got.State)
			}
		})
	}
}

func TestRefusals(t *testing.T) {
	m := machine(t, bmcstate.Config{})
	m.Raise(broken)
	done, err := m.Update()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Update(); !errors.Is(err, bmcstate.ErrUpdating) {
		t.Errorf("second update: %v", err)
	}
	if err := m.Restart(bmcstate.Reason{}); !errors.Is(err, bmcstate.ErrUpdating) {
		t.Errorf("restart while updating: %v", err)
	}
	done(errors.New("bad signature"))
	if err := m.Restart(bmcstate.Reason{}); err != nil {
		t.Errorf("restart after the update: %v", err)
	}
	if _, err := m.Update(); !errors.Is(err, bmcstate.ErrRestarting) {
		t.Errorf("update while restarting: %v", err)
	}
	if err := m.Restart(bmcstate.Reason{}); !errors.Is(err, bmcstate.ErrRestarting) {
		t.Errorf("second restart: %v", err)
	}
}

func TestStartTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		m := machine(t, bmcstate.Config{Parts: []string{"store", "net"}})
		go func() { _ = m.Run(ctx) }()
		m.Up("store")
		time.Sleep(2*time.Minute - time.Second)
		synctest.Wait()
		if got := m.Status().State; got != bmcstate.Starting {
			t.Errorf("before the time is over: %v", got)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		got := m.Status()
		if got.State != bmcstate.Degraded || len(got.Problems) != 1 || got.Problems[0].Part != "net" {
			t.Errorf("after it: %+v", got)
		}
	})
}

func TestRestartQuiesces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var order []string
		step := func(name string, err error) func(context.Context) error {
			return func(context.Context) error { order = append(order, name); return err }
		}
		start := time.Now()
		m := machine(t, bmcstate.Config{
			Quiesce: []func(context.Context) error{
				step("button", errors.New("stuck")),
				func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
				step("store", nil),
			},
			Reset: func(r bmcstate.Reason) { order = append(order, "reset "+r.Text) },
		})
		if err := m.Restart(bmcstate.Reason{Text: "asked"}); err != nil {
			t.Fatal(err)
		}
		if err := m.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
		if want := []string{"button", "store", "reset asked"}; !slices.Equal(order, want) {
			t.Errorf("order = %q, want %q", order, want)
		}
		if took := time.Since(start); took != 10*time.Second {
			t.Errorf("a step that hangs held up the restart for %v", took)
		}
	})
}

func TestNothingToWaitFor(t *testing.T) {
	var published []bmcstate.State
	m := machine(t, bmcstate.Config{Changed: func(s bmcstate.Status) { published = append(published, s.State) }})
	if got := m.Status().State; got != bmcstate.Ready || !slices.Equal(published, []bmcstate.State{bmcstate.Ready}) {
		t.Errorf("state = %v, published %v", got, published)
	}
}

func TestAcceptedRestartOutlivesTheContext(t *testing.T) {
	reset := false
	m := machine(t, bmcstate.Config{Reset: func(bmcstate.Reason) { reset = true }})
	if err := m.Restart(bmcstate.Reason{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := m.Run(ctx); err != nil || !reset {
		t.Errorf("err = %v, reset %v", err, reset)
	}
}

func TestConfigNeedsReset(t *testing.T) {
	if _, err := bmcstate.New(bmcstate.DefaultConfig()); !errors.Is(err, bmcstate.ErrConfig) {
		t.Errorf("err = %v", err)
	}
}
