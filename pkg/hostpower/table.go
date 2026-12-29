// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package hostpower

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/core/fsm"
)

type state uint8

const (
	unknown state = iota
	off
	poweringOn
	on
	shuttingDown
	forcingOff
	pause
	fault
)

type trigger uint8

const (
	wentOn trigger = iota + 1
	wentOff
	inputFailed
	pressOn
	pressSoft
	pressHard
	pressFailed
	accept // a request that needs no other state
	timeout
)

type transition = fsm.Transition[state, trigger]

func (m *Machine) table() (*fsm.Config[state, trigger, struct{}], error) {
	cycling := fsm.Guard[struct{}]{Name: "cycle", Fn: func(context.Context, struct{}) bool {
		return m.op != nil && m.op.Action == bmcdev.ActionCycle
	}}
	isOn := fsm.Guard[struct{}]{Name: "on", Fn: func(context.Context, struct{}) bool { return m.good }}

	t := m.cfg.Timing
	b := fsm.New[state, trigger, struct{}](unknown).Observe(m.moved)
	b.State(unknown).
		Reentry(inputFailed). // the first look failed
		Permit(wentOn, on).
		Permit(wentOff, off)
	b.State(off).
		Permit(wentOn, on).
		Permit(pressOn, poweringOn).
		Permit(inputFailed, unknown).
		Ignore(accept)
	b.State(poweringOn).
		Timeout(t.Rise, timeout).
		OnEntryFrom(timeout, m.pressAfterPause).
		Permit(wentOn, on).
		Permit(timeout, fault).
		Permit(pressFailed, fault).
		Permit(inputFailed, unknown)
	b.State(on).
		Permit(wentOff, off).
		Permit(pressSoft, shuttingDown).
		Permit(pressHard, forcingOff).
		Permit(inputFailed, unknown).
		Ignore(accept)
	b.State(shuttingDown).
		Timeout(t.Shutdown, timeout).
		Permit(wentOff, off).
		Permit(pressHard, forcingOff).
		Permit(timeout, on).
		Permit(inputFailed, unknown)
	b.State(forcingOff).
		Timeout(t.Force, timeout).
		Permit(wentOff, pause, cycling).
		Permit(wentOff, off).
		Permit(timeout, fault).
		Permit(inputFailed, unknown)
	b.State(pause).
		Timeout(t.Pause, timeout).
		Permit(wentOn, on).
		Permit(pressHard, off).
		Permit(timeout, poweringOn).
		Permit(inputFailed, unknown)
	b.State(fault).
		Permit(wentOn, on).
		Permit(wentOff, off).
		Permit(pressOn, poweringOn).
		Permit(pressSoft, shuttingDown).
		Permit(pressHard, forcingOff).
		Permit(accept, on, isOn).
		Permit(accept, off).
		Permit(inputFailed, unknown)
	return b.Build()
}

// pressAfterPause switches the host on for the second half of a power cycle, if
// it is still off.
func (m *Machine) pressAfterPause(ctx context.Context, _ transition, _ struct{}) error {
	var err error
	switch r := m.read(); {
	case r.good || r.err != nil || !m.keeps(r):
		err = errors.New("power good changed at the end of the pause")
	case m.pressed != 0:
		err = bmcdev.ErrPowerBusy // The button of the force off is stuck.
	default:
		err = m.press(bmcdev.PowerButton, m.cfg.Timing.On)
	}
	if err != nil {
		m.log(ctx, slog.LevelError, err.Error())
		return m.sm.Fire(ctx, pressFailed, struct{}{})
	}
	return nil
}

func (m *Machine) fire(ctx context.Context, t trigger) { m.fired(ctx, m.sm.Fire(ctx, t, struct{}{})) }

// fired logs a trigger that the table has no answer to, which is a mistake in
// the table.
func (m *Machine) fired(ctx context.Context, err error) {
	if err != nil {
		m.log(ctx, slog.LevelError, fmt.Sprintf("host power: %v", err))
	}
}

// moved draws the consequences of a transition: the button, the status and the
// end of the running action.
func (m *Machine) moved(ctx context.Context, tr transition, _ struct{}) {
	switch {
	case tr.Trigger == inputFailed:
		m.release = time.Now() // Nothing tells any more what the press does.
	case tr.Source == forcingOff && tr.Trigger == wentOff:
		// Holding on would press the button of a host that is off.
		m.release = time.Now().Add(m.cfg.Timing.ForceTail)
	}
	level, cause := m.cause(tr)
	was := m.Power()
	m.mu.Lock()
	m.status = Status{Power: m.power(), PowerGood: m.good, Fault: tr.Destination == fault, Since: time.Now(), Cause: cause}
	st := m.status
	m.mu.Unlock()

	switch tr.Destination {
	case poweringOn, shuttingDown, forcingOff, pause:
	default:
		if m.op == nil {
			m.changes.change(ctx, level, was, st)
		} else if m.op.Action != bmcdev.ActionReset && m.op.Action != bmcdev.ActionNMI {
			m.finish(ctx, level, cause)
		}
	}
	m.cfg.Changed(st)
}

// power returns the power state for the state of the machine.
func (m *Machine) power() bmcdev.PowerState {
	switch m.sm.State() {
	case unknown:
		return bmcdev.PowerUnknown
	case poweringOn:
		return bmcdev.PoweringOn
	case shuttingDown, forcingOff:
		return bmcdev.PoweringOff
	}
	if m.good {
		return bmcdev.PowerOn
	}
	return bmcdev.PowerOff
}

// cause tells people why the state changed, and how bad that is.
func (m *Machine) cause(tr transition) (slog.Level, string) {
	switch tr.Destination {
	case unknown:
		return slog.LevelError, fmt.Sprintf("the power state cannot be read: %v", m.inputErr)
	case fault:
		if tr.Trigger == pressFailed {
			return slog.LevelError, "the power button was not pressed after the pause"
		}
		if tr.Source == forcingOff {
			return slog.LevelError, fmt.Sprintf("the host is still on after %v", m.cfg.Timing.Force)
		}
		return slog.LevelError, fmt.Sprintf("the host did not come on within %v", m.cfg.Timing.Rise)
	case poweringOn, shuttingDown, forcingOff, pause:
		return slog.LevelInfo, m.op.Action.String() + " by " + m.op.Actor
	}
	switch {
	case tr.Source == unknown:
		return slog.LevelInfo, "first good reading"
	case tr.Source == shuttingDown && tr.Trigger == timeout:
		return slog.LevelWarn, fmt.Sprintf("the host is still running after %v", m.cfg.Timing.Shutdown)
	case tr.Source == pause && m.draining:
		return slog.LevelError, "cut off by a restart of the BMC, the host stays off"
	case tr.Source == pause && tr.Trigger == wentOn:
		return slog.LevelInfo, "the host came on by itself"
	case tr.Trigger == accept:
		return slog.LevelInfo, "the fault was acknowledged"
	case m.op != nil && tr.Source != on && tr.Source != off:
		return slog.LevelInfo, m.op.Action.String() + " by " + m.op.Actor
	}
	if !m.pushed.IsZero() && time.Since(m.pushed) < m.cfg.Timing.Shutdown {
		return slog.LevelInfo, "the power button of the front panel"
	}
	return slog.LevelInfo, "not by the BMC"
}
