// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/bmcstate"
	"src.kyanite.computer/cairn/pkg/hostpower"
)

// buttons is a host that is off until somebody presses its button.
type buttons struct {
	broken error // what Open returns besides

	mu      sync.Mutex
	on      bool
	pressed bool
	presses int
}

func (h *buttons) Open() (hostpower.Driver, error) { return h, h.broken }

func (*buttons) Buttons() []hostpower.Button { return []hostpower.Button{hostpower.PowerButton} }

func (h *buttons) PowerGood() (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.on, nil
}

func (h *buttons) Press(hostpower.Button) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.on, h.pressed = true, true
	h.presses++
	return nil
}

func (h *buttons) Release(hostpower.Button) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pressed = false
	return nil
}

func (h *buttons) state() (pressed bool, presses int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pressed, h.presses
}

// TestSwitchTheHost goes from the console over the bus to the button and back.
func TestSwitchTheHost(t *testing.T) {
	p := newPlatform()
	h := &buttons{}
	cfg := board(p)
	cfg.Host.Lines = h
	b := start(t, cfg)
	p.typeUntil(t, "power status", "host power: off for")
	p.typeUntil(t, "power on", "(power on by console)")
	if _, n := h.state(); n != 1 || b.host.Power() != bmcdev.PowerOn {
		t.Errorf("the button was pressed %d times, the host is %s", n, b.host.Power())
	}
}

// TestRestartWaitsForTheButton: a restart must not end a press of the button in
// the middle.
func TestRestartWaitsForTheButton(t *testing.T) {
	p := restartable{newPlatform(), make(chan struct{}, 1)}
	h := &buttons{}
	cfg := board(p)
	cfg.Host.Lines = h
	b := start(t, cfg)
	if err := b.power(t.Context(), bmcdev.PowerRequest{Action: bmcdev.ActionOn, Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := b.restart(bmcstate.Reason{Text: "test"}); err != nil {
		t.Fatal(err)
	}
	<-p.restarted
	if pressed, n := h.state(); pressed || n != 1 {
		t.Errorf("at the restart: pressed %v, %d times", pressed, n)
	}
	if err := b.power(t.Context(), bmcdev.PowerRequest{Action: bmcdev.ActionForceOff, Actor: "test"}); !errors.Is(err, bmcdev.ErrPowerBusy) {
		t.Errorf("a request on the way down: %v", err)
	}
}

type noLines struct{}

func (noLines) Open() (hostpower.Driver, error) { return nil, errBroken }

// TestBrokenLinesAreSaid has a host that cannot be reached, and one of which only
// a part works.
func TestBrokenLinesAreSaid(t *testing.T) {
	for want, lines := range map[string]HostLines{
		"host power: unknown for": noLines{},
		"host power: off for":     &buttons{broken: errBroken},
	} {
		p := newPlatform()
		cfg := board(p)
		cfg.Host.Lines = lines
		b := start(t, cfg)
		if ps := b.bmc.Status().Problems; len(ps) != 1 || ps[0].Part != partHost || !strings.Contains(ps[0].Text, errBroken.Error()) {
			t.Errorf("problems = %v", ps)
		}
		p.typeUntil(t, "power status", want)
	}
}
