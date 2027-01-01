// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/busview"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/hostpower"
	"src.kyanite.computer/cairn/pkg/panel"
	"src.kyanite.computer/cairn/pkg/restore"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

// brokenLines are lines to a host that did not open.
type brokenLines struct{ err error }

func (l brokenLines) PowerGood() (bool, error)  { return false, l.err }
func (brokenLines) Buttons() []bmcdev.Button    { return nil }
func (l brokenLines) Press(bmcdev.Button) error { return l.err }
func (brokenLines) Release(bmcdev.Button) error { return nil }

// startHost makes the machine that owns the power of the host. An error is why
// not all of the lines work.
func (b *BMC) startHost() error {
	if b.cfg.Host.Lines == nil {
		return nil
	}
	lines, broken := b.cfg.Host.Lines.Open()
	if lines == nil {
		if broken == nil {
			broken = errors.New("the lines to the host have no driver")
		}
		lines = brokenLines{broken}
	}
	cfg := hostpower.DefaultConfig()
	cfg.Driver, cfg.Timing = lines, b.cfg.Host.Timing
	cfg.PanelLocked = b.settings.PanelButtons() == config.PanelDisabled
	cfg.Changed = func(s hostpower.Status) {
		if b.states != nil && b.host != nil {
			b.states.SetHost(s, b.host.PowerActions())
		}
	}
	m, err := hostpower.New(cfg)
	if err != nil {
		return errors.Join(broken, err)
	}
	b.host = m
	cfg.Changed(m.Status()) // New has not told it, as there was no machine yet.
	return errors.Join(broken, b.startPanel(lines, cfg.PanelLocked), b.startRestore())
}

// startPanel makes the service for the buttons of the front panel. Without a bus
// they stay with the hardware.
func (b *BMC) startPanel(driver hostpower.Driver, locked bool) error {
	lines, ok := driver.(panel.Lines)
	if !ok || len(driver.Buttons()) == 0 || b.states == nil {
		return nil
	}
	view, err := b.newView(clientPanel, busview.CapPower)
	if err != nil {
		return err
	}
	handled := v1.PanelButtons_PANEL_BUTTONS_MANAGED
	if locked {
		handled = v1.PanelButtons_PANEL_BUTTONS_LOCKED
	}
	changed := func(on bool) {
		if on {
			b.states.SetPanel(handled)
		} else {
			b.states.SetPanel(v1.PanelButtons_PANEL_BUTTONS_DIRECT)
		}
	}
	changed(false)
	b.panel, err = panel.New(panel.Config{
		Lines: lines, Buttons: driver.Buttons(), Host: view, Healthy: b.pressable, Changed: changed, Settle: b.cfg.Host.settle,
	})
	return err
}

// hostAlive is how long the machine of the host may take for one round.
const hostAlive = 2 * time.Second

// startRestore makes the service that switches the host on after a power loss.
func (b *BMC) startRestore() error {
	if b.host == nil || b.states == nil || !slices.Contains(b.host.PowerActions(), bmcdev.ActionOn) {
		return nil
	}
	view, err := b.newView(clientRestore, busview.CapPower)
	if err != nil {
		return err
	}
	p, ok := b.cfg.Platform.(PowerMemory)
	b.restorer, err = restore.New(restore.Config{
		Host: view, Memory: b.settings, Lost: ok && p.PowerLost(),
		Policy: func() restore.Policy { return policies[b.settings.PowerRestore()] },
		Delay:  b.settings.PowerOnDelay,
		Settle: b.cfg.Host.settle,
	})
	b.restoreView = view
	return err
}

var policies = map[string]restore.Policy{
	config.RestoreOff: restore.StayOff, config.RestoreOn: restore.SwitchOn, config.RestoreLast: restore.AsBefore,
}

// restoreSettings are the settings of the restore policy as Redfish has them.
type restoreSettings struct{ *config.Manager }

// SetRestore implements [redfishbmc.Restore].
func (s restoreSettings) SetRestore(policy string, delay time.Duration) error {
	ed := s.NewEditor()
	if err := errors.Join(
		ed.Set(config.SettingPowerRestore, policy),
		ed.Set(config.SettingPowerOnDelay, strconv.Itoa(int(delay/time.Second))),
	); err != nil {
		return err
	}
	_, err := ed.Save()
	return err
}

// pressable returns why a press of a button would not get to the host.
func (b *BMC) pressable() error {
	switch {
	case !b.host.Alive(hostAlive):
		return errors.New("the power control does not run")
	case b.console.Host() == nil:
		return errors.New("the internal bus does not answer")
	}
	return nil
}

// power carries out a request that came over the bus.
func (b *BMC) power(ctx context.Context, r bmcdev.PowerRequest) error {
	if b.host == nil {
		return bmcdev.ErrPowerUnsupported
	}
	return b.host.RequestPower(ctx, r)
}

// drainHost lets go of the buttons before the BMC restarts.
func (b *BMC) drainHost(ctx context.Context) error {
	if b.host == nil {
		return nil
	}
	return b.host.Drain(ctx)
}

// stopPanel gives the buttons back to the hardware before the BMC restarts.
func (b *BMC) stopPanel(ctx context.Context) error {
	if b.panel == nil {
		return nil
	}
	return b.panel.Stop(ctx)
}

// hostSupplied is what the sensors go by: whether the supplies of the host are
// up. They still are while it shuts down.
func hostSupplied(v *busview.View) bmcdev.PowerState {
	switch v.Host().GetPowerState() {
	case v1.PowerState_POWER_STATE_ON, v1.PowerState_POWER_STATE_POWERING_OFF:
		return bmcdev.PowerOn
	case v1.PowerState_POWER_STATE_OFF, v1.PowerState_POWER_STATE_POWERING_ON:
		return bmcdev.PowerOff
	}
	return bmcdev.PowerUnknown
}
