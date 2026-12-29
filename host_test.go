// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/bmcstate"
	"src.kyanite.computer/cairn/pkg/config"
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

func (*buttons) Buttons() []bmcdev.Button { return []bmcdev.Button{bmcdev.PowerButton} }

func (h *buttons) PowerGood() (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.on, nil
}

func (h *buttons) Press(bmcdev.Button) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.on, h.pressed = true, true
	h.presses++
	return nil
}

func (h *buttons) Release(bmcdev.Button) error {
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

// frontPanel is a host whose buttons the BMC can take over.
type frontPanel struct {
	buttons

	finger, taken bool
}

func (h *frontPanel) Open() (hostpower.Driver, error) { return h, nil }

func (h *frontPanel) Held(bmcdev.Button) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.finger, nil
}

func (h *frontPanel) TakeOver() error { h.set(&h.taken, true); return nil }

func (h *frontPanel) PassOn() error { h.set(&h.taken, false); return nil }

func (h *frontPanel) set(what *bool, on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	*what = on
}

// TestFrontPanel goes from a finger over the bus to the host.
func TestFrontPanel(t *testing.T) {
	for want, setting := range map[string]string{"handled by the BMC": config.PanelEnabled, "disabled": config.PanelDisabled} {
		t.Run(setting, func(t *testing.T) {
			p := newPlatform()
			h := &frontPanel{}
			cfg := board(p)
			cfg.Host.Lines, cfg.Host.settle = h, 50*time.Millisecond
			cfg.Defaults.PanelButtons = true
			kv := ramStore(t)
			ed := config.New(kv, cfg.Defaults).NewEditor()
			if err := ed.Set(config.SettingPanelButtons, setting); err != nil {
				t.Fatal(err)
			}
			if _, err := ed.Save(); err != nil {
				t.Fatal(err)
			}
			cfg.Store = store{kv: kv}
			b := start(t, cfg)
			p.typeUntil(t, "show system", "Front panel: "+want)
			h.set(&h.finger, true)
			if setting == config.PanelDisabled {
				p.typeUntil(t, "show log", "the buttons of the front panel are disabled")
			} else {
				p.typeUntil(t, "power status", "(the power button of the front panel)")
				if pressed, _ := h.state(); !pressed {
					t.Error("the button was let go before the finger")
				}
			}
			if _, n := h.state(); (n == 1) != (setting == config.PanelEnabled) {
				t.Errorf("the button was pressed %d times", n)
			}
			if err := b.stopPanel(t.Context()); err != nil || h.taken {
				t.Errorf("stopPanel = %v, taken over = %v", err, h.taken)
			}
		})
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
