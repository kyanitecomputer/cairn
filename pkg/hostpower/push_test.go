// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package hostpower_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
)

func (r *rig) push(a bmcdev.PowerAction) error {
	return r.RequestPower(r.t.Context(), bmcdev.PowerRequest{Action: a, Actor: bmcdev.SourcePanel, Source: bmcdev.SourcePanel})
}

func (r *rig) finger(down bool) { r.host.with(func() { r.host.finger = down }) }

// TestPush presses the button of the panel for different times.
func TestPush(t *testing.T) {
	tests := []struct {
		name  string
		on    bool
		held  time.Duration
		log   []string
		power bmcdev.PowerState
	}{
		{"a tap that is over already", false, 0, []string{"1s press 1", "1.1s release 1"}, bmcdev.PowerOn},
		{"off, one second", false, time.Second, []string{"1s press 1", "2.01s release 1"}, bmcdev.PowerOn},
		{"on, five seconds", true, 5 * time.Second, []string{"1s press 1", "6.01s release 1"}, bmcdev.PowerOff},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run(t, &host{on: tt.on}, func(r *rig) {
				r.after(time.Second)
				r.finger(tt.held > 0)
				if err := r.push(bmcdev.ActionPush); err != nil {
					t.Fatal(err)
				}
				if tt.held > 0 {
					if err := r.ask(bmcdev.ActionOn); !tt.on && !errors.Is(err, bmcdev.ErrPowerBusy) {
						t.Errorf("a request during the press: %v", err)
					}
				}
				r.after(tt.held)
				r.finger(false)
				r.after(5 * time.Second)
				if got := r.host.presses(); !slices.Equal(got, tt.log) {
					t.Errorf("presses = %v, want %v", got, tt.log)
				}
				r.expect(tt.power, false)
				if c := r.Status().Cause; c != "the power button of the front panel" {
					t.Errorf("cause = %q", c)
				}
				r.logged("power button pressed")
				r.logged("power button released (front panel)")
			})
		})
	}
}

// TestDrainEndsAPush: the hardware takes over from the finger.
func TestDrainEndsAPush(t *testing.T) {
	run(t, &host{on: true}, func(r *rig) {
		r.after(time.Second)
		r.finger(true)
		if err := r.push(bmcdev.ActionPush); err != nil {
			t.Fatal(err)
		}
		r.after(time.Second)
		if err := r.Drain(r.t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, want := r.host.presses(), []string{"1s press 1", "2s release 1"}; !slices.Equal(got, want) {
			t.Errorf("presses = %v, want %v", got, want)
		}
		if err := r.push(bmcdev.ActionPush); !errors.Is(err, bmcdev.ErrPowerBusy) {
			t.Errorf("a push after the drain: %v", err)
		}
	})
}

func TestLockedPanel(t *testing.T) {
	run(t, &host{on: true, locked: true}, func(r *rig) {
		r.after(time.Second)
		for _, a := range []bmcdev.PowerAction{bmcdev.ActionPush, bmcdev.ActionReset, bmcdev.ActionNMI} {
			if err := r.push(a); !errors.Is(err, bmcdev.ErrPanelLocked) {
				t.Errorf("%v from the panel: %v", a, err)
			}
		}
		r.logged("the buttons of the front panel are disabled")
		if len(r.host.presses()) != 0 {
			t.Errorf("presses = %v", r.host.presses())
		}
		if err := r.ask(bmcdev.ActionReset); err != nil {
			t.Errorf("a reset by the admin: %v", err)
		}
	})
}

func TestAlive(t *testing.T) {
	run(t, &host{}, func(r *rig) {
		r.after(time.Minute)
		if !r.Alive(time.Second) {
			t.Error("a running machine is not alive")
		}
	})
}
