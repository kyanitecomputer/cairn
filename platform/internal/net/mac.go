// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"context"
	"errors"
	"fmt"
	"time"

	"src.kyanite.computer/aspeed-go/hal/scu"
)

// SCU registers and bits of the two MACs of the AST2400 and AST2500 (AST2500
// datasheet v1.8, SCU04 and SCU0C), and the waits that the note on SCU0C asks for.
const (
	scuClockStop = 0x0c

	resetMAC1     = 1 << 11
	resetMAC2     = 1 << 12
	clockStopMAC1 = 1 << 20
	clockStopMAC2 = 1 << 21

	macResetHold = 100 * time.Microsecond
	macClockWait = 10 * time.Millisecond
)

var (
	errNoMAC  = errors.New("net: no such MAC")
	errMACOff = errors.New("net: the MAC stays off")
)

// macStart starts the MAC of a service before the service runs. It outlives
// the service, so that a restart finds the MAC running and leaves it alone.
type macStart struct {
	port Port
	// begin starts the MAC after its reset, if the service does not.
	begin func() error
	// note takes each failure, and nil once the MAC runs after one.
	note func(error)
	// retryMin and retryMax bound the pause before the next try.
	retryMin, retryMax time.Duration

	done bool
}

// serve starts the MAC unless it has done so before, then runs the service. It
// tries again until the MAC runs, and does not return the failures: the
// supervisor gives up on everything after a few restarts, and a dead MAC must
// not take the console and the other port along.
func (m *macStart) serve(ctx context.Context, run func(context.Context) error) error {
	failed := false
	for pause := m.retryMin; !m.done; pause = min(pause*2, m.retryMax) {
		err := m.try()
		if err == nil {
			m.done = true
			break
		}
		failed = true
		m.note(fmt.Errorf("start %s: %w", m.port.Name, err))
		if err := sleep(ctx, pause); err != nil {
			return err
		}
	}
	if failed {
		m.note(nil)
	}
	return run(ctx)
}

func (m *macStart) try() error {
	if err := m.port.Enable(); err != nil {
		return err
	}
	if m.begin == nil {
		return nil
	}
	return m.begin()
}

// EnableMAC takes MAC 1 or 2 of an AST2400 or AST2500 out of reset with its
// clock running. It sleeps between the steps, and lets others change the SCU
// meanwhile.
func EnableMAC(u scu.Unit, index int) error {
	var reset, stop uint32
	switch index {
	case 1:
		reset, stop = resetMAC1, clockStopMAC1
	case 2:
		reset, stop = resetMAC2, clockStopMAC2
	default:
		return fmt.Errorf("%w: %d", errNoMAC, index)
	}
	u.Update(scu.Reset, 0, reset)
	time.Sleep(macResetHold)
	u.Update(scuClockStop, stop, 0)
	time.Sleep(macClockWait)
	u.ReleaseReset(reset)
	if rst, clk := u.Read(scu.Reset), u.Read(scuClockStop); rst&reset != 0 || clk&stop != 0 {
		return fmt.Errorf("%w: SCU04 %#08x, SCU0C %#08x", errMACOff, rst, clk)
	}
	return nil
}
