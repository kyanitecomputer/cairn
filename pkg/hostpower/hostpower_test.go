// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package hostpower_test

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
	"src.kyanite.computer/cairn/pkg/hostpower"
)

var errBroken = errors.New("broken")

// host is a computer with front panel buttons, on the clock of a synctest
// bubble. It comes on 455 ms after a press while it is off, and goes off
// 4.005 s into a press while it is on, never at the moment of a look.
type host struct {
	mu       sync.Mutex
	on       bool
	inputErr error
	looks    []bool // what the next looks at the input see instead of on
	pressErr error
	stuck    int  // so many calls of Release fail
	dead     bool // does not react to the buttons
	obedient bool // shuts down 3 s after a short press
	buttons  []bmcdev.Button
	finger   bool   // on the power button of the panel
	locked   bool   // the config refuses the panel
	ready    []bool // what the host was told

	down  time.Time
	gen   int // of the last press
	log   []string
	start time.Time
}

func (h *host) note(what string) {
	h.log = append(h.log, fmt.Sprintf("%v %s", time.Since(h.start).Round(10*time.Millisecond), what))
}

// presses returns what was done to the buttons, and when.
func (h *host) presses() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.log)
}

func (h *host) set(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.on = on
}

func (h *host) with(fn func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fn()
}

func (h *host) PowerGood() (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.looks) > 0 {
		on := h.looks[0]
		h.looks = h.looks[1:]
		return on, h.inputErr
	}
	return h.on, h.inputErr
}

func (h *host) Buttons() []bmcdev.Button { return h.buttons }

func (h *host) Announce(ready bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ready = append(h.ready, ready)
	return errBroken // which stops nothing
}

func (h *host) Held(b bmcdev.Button) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.finger && b == bmcdev.PowerButton, nil
}

func (h *host) Press(b bmcdev.Button) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pressErr != nil {
		return h.pressErr
	}
	if !h.down.IsZero() {
		panic("two buttons at once")
	}
	h.down = time.Now()
	h.gen++
	h.note(fmt.Sprintf("press %d", b))
	if b != bmcdev.PowerButton || h.dead {
		return nil
	}
	wasOn, gen := h.on, h.gen
	delay := 455 * time.Millisecond
	if wasOn {
		delay = 4005 * time.Millisecond
	}
	time.AfterFunc(delay, func() {
		h.with(func() {
			if !wasOn || h.gen == gen && !h.down.IsZero() {
				h.on = !wasOn
			}
		})
	})
	return nil
}

func (h *host) Release(b bmcdev.Button) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stuck > 0 {
		h.stuck--
		return errBroken
	}
	held := time.Since(h.down)
	h.down = time.Time{}
	h.note(fmt.Sprintf("release %d", b))
	if b == bmcdev.PowerButton && h.on && h.obedient && held < time.Second {
		time.AfterFunc(3*time.Second, func() { h.set(false) })
	}
	return nil
}

// buffer is a log that is read while the machine runs.
type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// rig is a running machine on a host.
type rig struct {
	*hostpower.Machine
	t      *testing.T
	host   *host
	log    buffer
	states []string
}

func run(t *testing.T, h *host, test func(r *rig)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		h.start = time.Now()
		if h.buttons == nil {
			h.buttons = []bmcdev.Button{bmcdev.PowerButton, bmcdev.ResetButton, bmcdev.NMIButton}
		}
		r := &rig{t: t, host: h}
		cfg := hostpower.DefaultConfig()
		cfg.Driver = h
		cfg.PanelLocked = h.locked
		cfg.Log = slog.New(slog.NewTextHandler(&r.log, nil))
		cfg.Changed = func(s hostpower.Status) {
			name := s.Power.String()
			if s.Fault {
				name += " fault"
			}
			r.states = append(r.states, name)
		}
		m, err := hostpower.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		r.Machine = m
		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() { _ = m.Run(ctx); close(ended) }()
		test(r)
		cancel()
		<-ended
	})
}

func (r *rig) ask(a bmcdev.PowerAction) error {
	return r.RequestPower(r.t.Context(), bmcdev.PowerRequest{Action: a, Actor: "admin", Source: "test"})
}

func (r *rig) after(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func (r *rig) expect(power bmcdev.PowerState, fault bool) {
	r.t.Helper()
	if s := r.Status(); s.Power != power || s.Fault != fault {
		r.t.Errorf("status = %v, fault %v (%s), want %v, fault %v", s.Power, s.Fault, s.Cause, power, fault)
	}
}

func (r *rig) logged(what string) {
	r.t.Helper()
	if !strings.Contains(r.log.String(), what) {
		r.t.Errorf("the log lacks %q:\n%s", what, r.log.String())
	}
}

// TestAnnounce tells the host that the BMC is there while it is.
func TestAnnounce(t *testing.T) {
	h := &host{}
	run(t, h, func(r *rig) {
		r.after(time.Second)
		if !slices.Equal(h.ready, []bool{true}) {
			t.Errorf("a running machine told the host %v", h.ready)
		}
		if err := r.Drain(r.t.Context()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(h.ready, []bool{true, false}) {
			t.Errorf("a drained machine told the host %v", h.ready)
		}
		r.logged("tell the host whether the BMC is ready: broken")
	})
	if h.ready[len(h.ready)-1] {
		t.Error("the BMC still counts as ready after the end")
	}
}

// TestActions goes through what a request does from off and on, the lengths of
// the presses and the states on the way.
func TestActions(t *testing.T) {
	tests := []struct {
		name    string
		host    *host
		action  bmcdev.PowerAction
		presses []string
		states  []string
		log     string
	}{
		{
			"on", &host{}, bmcdev.ActionOn,
			[]string{"0s press 1", "500ms release 1"},
			[]string{"off", "powering on", "on"}, "power on: power on by admin",
		},
		{
			"on, dead host", &host{dead: true}, bmcdev.ActionOn,
			[]string{"0s press 1", "500ms release 1"},
			[]string{"off", "powering on", "off fault"}, "did not come on within 5s",
		},
		{
			"on when on", &host{on: true}, bmcdev.ActionOn, nil,
			[]string{"on"}, "power on: no change, the host is on",
		},
		{
			"graceful", &host{on: true, obedient: true}, bmcdev.ActionGracefulOff,
			[]string{"0s press 1", "100ms release 1"},
			[]string{"on", "powering off", "off"}, "graceful shutdown: graceful shutdown by admin",
		},
		{
			"graceful, ignored", &host{on: true}, bmcdev.ActionGracefulOff,
			[]string{"0s press 1", "100ms release 1"},
			[]string{"on", "powering off", "on"}, "still running after 5m0s",
		},
		{
			"graceful when off", &host{}, bmcdev.ActionGracefulOff, nil,
			[]string{"off"}, "graceful shutdown: no change, the host is off",
		},
		{
			"force off", &host{on: true}, bmcdev.ActionForceOff,
			[]string{"0s press 1", "4.12s release 1"},
			[]string{"on", "powering off", "off"}, "force off: force off by admin",
		},
		{
			"force off, dead host", &host{on: true, dead: true}, bmcdev.ActionForceOff,
			[]string{"0s press 1", "6s release 1"},
			[]string{"on", "powering off", "on fault"}, "still on after 6s",
		},
		{
			"force off when off", &host{}, bmcdev.ActionForceOff, nil,
			[]string{"off"}, "force off: no change",
		},
		{
			"cycle", &host{on: true}, bmcdev.ActionCycle,
			[]string{"0s press 1", "4.12s release 1", "9.03s press 1", "9.53s release 1"},
			[]string{"on", "powering off", "off", "powering on", "on"}, "power cycle: power cycle by admin",
		},
		{
			"reset", &host{on: true}, bmcdev.ActionReset,
			[]string{"0s press 2", "500ms release 2"}, []string{"on"}, "reset: sent",
		},
		{
			"NMI", &host{on: true}, bmcdev.ActionNMI,
			[]string{"0s press 3", "100ms release 3"}, []string{"on"}, "NMI: sent",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run(t, tt.host, func(r *rig) {
				if err := r.ask(tt.action); err != nil {
					t.Fatal(err)
				}
				r.after(6 * time.Minute)
				if !slices.Equal(r.host.presses(), tt.presses) {
					t.Errorf("presses = %q, want %q", r.host.presses(), tt.presses)
				}
				if !slices.Equal(r.states, tt.states) {
					t.Errorf("states = %q, want %q", r.states, tt.states)
				}
				r.logged(tt.log)
			})
		})
	}
}

// TestRefused goes through the requests that contradict the state.
func TestRefused(t *testing.T) {
	all := []bmcdev.PowerAction{
		bmcdev.ActionOn, bmcdev.ActionGracefulOff, bmcdev.ActionForceOff,
		bmcdev.ActionReset, bmcdev.ActionCycle, bmcdev.ActionNMI,
	}
	except := func(a bmcdev.PowerAction) []bmcdev.PowerAction {
		return slices.DeleteFunc(slices.Clone(all), func(b bmcdev.PowerAction) bool { return a == b })
	}
	tests := []struct {
		name    string
		host    *host
		prepare func(r *rig)
		actions []bmcdev.PowerAction
		want    error
	}{
		{
			"off", &host{}, func(*rig) {},
			[]bmcdev.PowerAction{bmcdev.ActionReset, bmcdev.ActionCycle, bmcdev.ActionNMI}, bmcdev.ErrPowerState,
		},
		{"unknown", &host{inputErr: errBroken}, func(*rig) {}, all, bmcdev.ErrPowerState},
		{"no buttons", &host{buttons: []bmcdev.Button{}}, func(*rig) {}, all, bmcdev.ErrPowerUnsupported},
		{"no such action", &host{}, func(*rig) {}, []bmcdev.PowerAction{0, 99, bmcdev.ActionPush}, bmcdev.ErrPowerUnsupported},
		{"button held at the front", &host{pressErr: errBroken}, func(*rig) {}, []bmcdev.PowerAction{bmcdev.ActionOn}, errBroken},
		{"powering on", &host{dead: true}, func(r *rig) { _ = r.ask(bmcdev.ActionOn); r.after(time.Second) }, all, bmcdev.ErrPowerBusy},
		{"forcing off", &host{on: true}, func(r *rig) { _ = r.ask(bmcdev.ActionForceOff) }, all, bmcdev.ErrPowerBusy},
		{
			"shutting down", &host{on: true},
			func(r *rig) { _ = r.ask(bmcdev.ActionGracefulOff); r.after(time.Second) },
			except(bmcdev.ActionForceOff), bmcdev.ErrPowerBusy,
		},
		{
			"pause of a cycle", &host{on: true}, func(r *rig) { _ = r.ask(bmcdev.ActionCycle); r.after(6 * time.Second) },
			except(bmcdev.ActionForceOff), bmcdev.ErrPowerBusy,
		},
		{"during a reset", &host{on: true}, func(r *rig) { _ = r.ask(bmcdev.ActionReset) }, all, bmcdev.ErrPowerBusy},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run(t, tt.host, func(r *rig) {
				tt.prepare(r)
				presses, power := len(r.host.presses()), r.Power()
				for _, a := range tt.actions {
					if err := r.ask(a); !errors.Is(err, tt.want) {
						t.Errorf("%v: err = %v, want %v", a, err, tt.want)
					}
				}
				if len(r.host.presses()) != presses || r.Power() != power {
					t.Errorf("a refused request did something: %q, %v", r.host.presses()[presses:], r.Power())
				}
				r.logged("refused")
			})
		})
	}
	t.Run("without an actor", func(t *testing.T) {
		run(t, &host{}, func(r *rig) {
			if err := r.RequestPower(r.t.Context(), bmcdev.PowerRequest{Action: bmcdev.ActionOn}); err == nil {
				t.Error("accepted")
			}
		})
	})
}

func TestForceOffEndsAWait(t *testing.T) {
	t.Run("of a shutdown", func(t *testing.T) {
		run(t, &host{on: true}, func(r *rig) {
			_ = r.ask(bmcdev.ActionGracefulOff)
			r.after(time.Second)
			if err := r.ask(bmcdev.ActionForceOff); err != nil {
				t.Fatal(err)
			}
			r.after(5 * time.Second)
			r.expect(bmcdev.PowerOff, false)
			r.logged("graceful shutdown: replaced by force off")
		})
	})
	t.Run("of a cycle", func(t *testing.T) {
		run(t, &host{on: true}, func(r *rig) {
			_ = r.ask(bmcdev.ActionCycle)
			r.after(6 * time.Second)
			if err := r.ask(bmcdev.ActionForceOff); err != nil {
				t.Fatal(err)
			}
			r.after(time.Minute)
			r.expect(bmcdev.PowerOff, false)
			if len(r.host.presses()) != 2 {
				t.Errorf("presses = %q", r.host.presses())
			}
		})
	})
}

// TestInput goes through what the input does without a request.
func TestInput(t *testing.T) {
	t.Run("panel button", func(t *testing.T) {
		run(t, &host{}, func(r *rig) {
			r.after(time.Second)
			r.host.set(true)
			r.after(time.Second)
			r.expect(bmcdev.PowerOn, false)
			r.host.set(false)
			r.after(time.Second)
			r.expect(bmcdev.PowerOff, false)
			r.logged("host power is off: not by the BMC")
		})
	})
	t.Run("glitch", func(t *testing.T) {
		run(t, &host{on: true}, func(r *rig) {
			r.after(95 * time.Millisecond)
			r.host.set(false)
			r.after(8 * time.Millisecond)
			r.host.set(true)
			r.after(time.Second)
			if len(r.states) != 1 {
				t.Errorf("states = %q", r.states)
			}
		})
	})
	t.Run("fails and comes back", func(t *testing.T) {
		run(t, &host{on: true}, func(r *rig) {
			_ = r.ask(bmcdev.ActionForceOff)
			r.after(time.Second)
			r.host.with(func() { r.host.inputErr = errBroken })
			r.after(50 * time.Millisecond)
			r.expect(bmcdev.PowerUnknown, false)
			if last := r.host.presses()[len(r.host.presses())-1]; !strings.Contains(last, "release") {
				t.Errorf("the button is held blindly: %q", r.host.presses())
			}
			r.logged("force off: the power state cannot be read: broken")
			r.host.with(func() { r.host.inputErr = nil })
			r.after(time.Second)
			r.expect(bmcdev.PowerOn, false)
		})
	})
	t.Run("comes on in the pause of a cycle", func(t *testing.T) {
		run(t, &host{on: true}, func(r *rig) {
			_ = r.ask(bmcdev.ActionCycle)
			r.after(6 * time.Second)
			r.host.set(true)
			r.after(time.Minute)
			r.expect(bmcdev.PowerOn, false)
			r.logged("the host came on by itself")
			if len(r.host.presses()) != 2 {
				t.Errorf("a press for a host that is on: %q", r.host.presses())
			}
		})
	})
	t.Run("changes right before a request", func(t *testing.T) {
		run(t, &host{on: true}, func(r *rig) {
			r.after(110 * time.Millisecond)
			r.host.set(false)
			if err := r.ask(bmcdev.ActionGracefulOff); err != nil {
				t.Error(err)
			}
			if len(r.host.presses()) != 0 {
				t.Errorf("the press switches the host on: %q", r.host.presses())
			}
		})
	})
}

func TestFaultEnds(t *testing.T) {
	broken := func(r *rig) {
		_ = r.ask(bmcdev.ActionOn)
		r.after(6 * time.Second)
		r.expect(bmcdev.PowerOff, true)
	}
	t.Run("input changes", func(t *testing.T) {
		run(t, &host{dead: true}, func(r *rig) {
			broken(r)
			r.host.set(true)
			r.after(time.Second)
			r.expect(bmcdev.PowerOn, false)
		})
	})
	t.Run("new request", func(t *testing.T) {
		run(t, &host{dead: true}, func(r *rig) {
			broken(r)
			r.host.with(func() { r.host.dead = false })
			if err := r.ask(bmcdev.ActionOn); err != nil {
				t.Fatal(err)
			}
			r.expect(bmcdev.PoweringOn, false)
			r.after(time.Second)
			r.expect(bmcdev.PowerOn, false)
		})
	})
	t.Run("request for the state it is in", func(t *testing.T) {
		run(t, &host{dead: true}, func(r *rig) {
			broken(r)
			if err := r.ask(bmcdev.ActionForceOff); err != nil {
				t.Fatal(err)
			}
			r.expect(bmcdev.PowerOff, false)
		})
	})
	t.Run("second half of a cycle cannot press", func(t *testing.T) {
		run(t, &host{on: true}, func(r *rig) {
			_ = r.ask(bmcdev.ActionCycle)
			r.after(6 * time.Second)
			r.host.with(func() { r.host.pressErr = errBroken })
			r.after(5 * time.Second)
			r.expect(bmcdev.PowerOff, true)
			r.logged("power cycle: the power button was not pressed after the pause")
		})
	})
}

func TestDrain(t *testing.T) {
	run(t, &host{on: true}, func(r *rig) {
		_ = r.ask(bmcdev.ActionForceOff)
		if err := r.Drain(r.t.Context()); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(r.host.start); took < 4*time.Second || len(r.host.presses()) != 2 {
			t.Errorf("drained after %v with %q", took, r.host.presses())
		}
		if err := r.ask(bmcdev.ActionOn); !errors.Is(err, bmcdev.ErrPowerBusy) {
			t.Errorf("a request after it: %v", err)
		}
	})
}

func TestReleaseIsRepeated(t *testing.T) {
	run(t, &host{stuck: 3}, func(r *rig) {
		_ = r.ask(bmcdev.ActionOn)
		r.after(time.Second)
		if want := []string{"0s press 1", "530ms release 1"}; !slices.Equal(r.host.presses(), want) {
			t.Errorf("presses = %q, want %q", r.host.presses(), want)
		}
		if n := strings.Count(r.log.String(), "cannot release"); n != 1 {
			t.Errorf("%d log records, want 1", n)
		}
	})
}

func TestReleaseWhenRunEnds(t *testing.T) {
	for _, stuck := range []int{0, 3} {
		h := &host{on: true, stuck: stuck}
		run(t, h, func(r *rig) { _ = r.ask(bmcdev.ActionForceOff) })
		if len(h.log) != 2 {
			t.Errorf("Release fails %d times: presses = %q", stuck, h.log)
		}
	}
}

func TestNoPressAfterDrain(t *testing.T) {
	for name, wait := range map[string]time.Duration{"while the button is held": time.Second, "in the pause": 6 * time.Second} {
		t.Run(name, func(t *testing.T) {
			run(t, &host{on: true}, func(r *rig) {
				_ = r.ask(bmcdev.ActionCycle)
				r.after(wait)
				if err := r.Drain(r.t.Context()); err != nil {
					t.Fatal(err)
				}
				r.after(time.Minute)
				if got := r.host.presses(); len(got) != 2 {
					t.Errorf("presses = %q", got)
				}
				r.expect(bmcdev.PowerOff, false)
				r.logged("power cycle: cut off by a restart of the BMC")
			})
		})
	}
}

// TestNoPressOnADoubtfulInput has the host change while a request comes in.
func TestNoPressOnADoubtfulInput(t *testing.T) {
	t.Run("request", func(t *testing.T) {
		run(t, &host{}, func(r *rig) {
			r.after(50 * time.Millisecond)
			r.host.with(func() { r.host.looks = []bool{true, false} })
			if err := r.ask(bmcdev.ActionOn); !errors.Is(err, bmcdev.ErrPowerState) {
				t.Errorf("err = %v", err)
			}
			if got := r.host.presses(); len(got) != 0 {
				t.Errorf("presses = %q", got)
			}
			if err := r.ask(bmcdev.ActionOn); err != nil {
				t.Errorf("once the input is steady: %v", err)
			}
		})
	})
	t.Run("end of the pause", func(t *testing.T) {
		run(t, &host{on: true}, func(r *rig) {
			_ = r.ask(bmcdev.ActionCycle)
			r.after(9 * time.Second)
			r.host.with(func() { r.host.looks = []bool{false, true, true, true, true, true} })
			r.after(time.Minute)
			if got := r.host.presses(); len(got) != 2 {
				t.Errorf("presses = %q", got)
			}
		})
	})
}

func TestInputFailureReleasesEveryButton(t *testing.T) {
	for _, a := range []bmcdev.PowerAction{bmcdev.ActionReset, bmcdev.ActionOn} {
		run(t, &host{on: a == bmcdev.ActionReset}, func(r *rig) {
			_ = r.ask(a)
			r.after(55 * time.Millisecond)
			r.host.with(func() { r.host.inputErr = errBroken })
			r.after(100 * time.Millisecond)
			if got := r.host.presses(); len(got) != 2 {
				t.Errorf("%v: presses = %q", a, got)
			}
		})
	}
}

func TestFirstLookFails(t *testing.T) {
	run(t, &host{inputErr: errBroken}, func(r *rig) {
		r.after(time.Second)
		if got := r.Status().Cause; !strings.Contains(got, "broken") {
			t.Errorf("cause = %q", got)
		}
		if len(r.states) != 1 {
			t.Errorf("states = %q", r.states)
		}
	})
}

func TestFlappingInputIsCounted(t *testing.T) {
	run(t, &host{}, func(r *rig) {
		for i := range 200 {
			r.host.set(i%2 == 0)
			r.after(time.Second)
		}
		if n := strings.Count(r.log.String(), "\n"); n > 20 {
			t.Errorf("%d log records", n)
		}
		r.after(20 * time.Minute)
		r.logged("more times and is off")
	})
}

func TestConfig(t *testing.T) {
	for name, cfg := range map[string]hostpower.Config{
		"no driver":     {},
		"negative time": {Driver: &host{}, Timing: hostpower.Timing{Poll: -1}},
		"press too long": {
			Driver: &host{},
			Timing: hostpower.Timing{On: 6 * time.Second},
		},
	} {
		if _, err := hostpower.New(cfg); !errors.Is(err, hostpower.ErrConfig) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
