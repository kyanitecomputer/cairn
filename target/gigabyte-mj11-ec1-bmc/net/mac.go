// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"errors"
	"fmt"
	"time"

	"src.kyanite.computer/aspeed-go/hal/scu"
)

// SCU registers and bits of the two MACs (AST2500 datasheet v1.8, SCU04 and
// SCU0C), and the waits that the note on SCU0C asks for.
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

// enableMAC takes MAC 1 or 2 out of reset with its clock running. It sleeps
// between the steps, and lets others change the SCU meanwhile.
func enableMAC(u scu.Unit, index int) error {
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
