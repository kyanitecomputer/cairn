// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"sync"
	"testing"
	"testing/synctest"
)

// fakeLink is a port's link that a test moves.
type fakeLink struct {
	mu      sync.Mutex
	st      LinkState
	changed chan struct{}
}

func newFakeLink() *fakeLink { return &fakeLink{changed: make(chan struct{}, 1)} }

func (l *fakeLink) State() LinkState {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.st
}

func (l *fakeLink) Changes() <-chan struct{} { return l.changed }

func (l *fakeLink) set(up bool) {
	l.mu.Lock()
	if up && !l.st.Up {
		l.st.UpCount++
	}
	l.st.Up = up
	l.mu.Unlock()
	select {
	case l.changed <- struct{}{}:
	default:
	}
}

func TestSelectorPorts(t *testing.T) {
	type step struct {
		name         string
		dedicated    bool
		shared       bool
		want         int
		wantNewLease bool
	}
	tests := []struct {
		mode  Mode
		steps []step
	}{
		{ModeDedicated, []step{
			{"both down", false, false, PortDedicated, false},
			{"shared up", false, true, PortDedicated, false},
			{"dedicated up", true, true, PortDedicated, true},
		}},
		{ModeShared, []step{
			{"both down", false, false, PortShared, false},
			{"dedicated up", true, false, PortShared, false},
			{"shared up", true, true, PortShared, true},
		}},
		{ModeFailover, []step{
			{"both down: stay on the dedicated port", false, false, PortDedicated, false},
			{"dedicated up", true, false, PortDedicated, true},
			{"dedicated lost, shared up", false, true, PortShared, true},
			{"both up: back to the dedicated port", true, true, PortDedicated, true},
			{"dedicated lost, shared lost: stay where the link was", false, false, PortDedicated, false},
			{"shared only", false, true, PortShared, true},
			{"shared lost: stay", false, false, PortShared, false},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.mode.String(), func(t *testing.T) {
			d, s := newFakeLink(), newFakeLink()
			sel := NewSelector(tt.mode, d, s)
			if sel.Mode() != tt.mode {
				t.Fatalf("Mode = %v", sel.Mode())
			}
			prev := sel.State().UpCount
			for _, st := range tt.steps {
				d.set(st.dedicated)
				s.set(st.shared)
				if got := sel.Active(); got != st.want {
					t.Errorf("%s: active %s, want %s", st.name, PortName(got), PortName(st.want))
				}
				state := sel.State()
				if (state.UpCount != prev) != st.wantNewLease {
					t.Errorf("%s: UpCount %d (was %d), new lease expected %v", st.name, state.UpCount, prev, st.wantNewLease)
				}
				prev = state.UpCount
				want := []bool{st.dedicated, st.shared}[st.want]
				if state.Up != want {
					t.Errorf("%s: Up = %v, want the active port's %v", st.name, state.Up, want)
				}
			}
		})
	}
}

func TestSelectorForwardsChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, s := newFakeLink(), newFakeLink()
		sel := NewSelector(ModeFailover, d, s)
		go func() { _ = sel.Run(t.Context()) }()
		synctest.Wait()
		select {
		case <-sel.Changes():
			t.Fatal("change without a cause")
		default:
		}
		for name, port := range map[string]*fakeLink{"dedicated": d, "shared": s} {
			port.set(true)
			synctest.Wait()
			select {
			case <-sel.Changes():
			default:
				t.Errorf("no change after the %s link came up", name)
			}
		}
	})
}
