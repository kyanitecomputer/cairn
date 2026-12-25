// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package hostlink sets up what the MJ11-EC1 BMC shares with its host at the
// start of the BMC: it closes the host's ways into the BMC, and does for the
// host what its firmware used to do through one of them.
package hostlink

import (
	"errors"
	"fmt"
	"log/slog"

	"src.kyanite.computer/aspeed-go/hal/hostbridge"
	"src.kyanite.computer/aspeed-go/hal/scu"
	"src.kyanite.computer/core/telemetry/keys"
)

// SCU registers for the pins of UART1, which is the COM1 header (AST2500
// datasheet v1.8, SCU84 and SCU90).
const (
	scuPins2 = 0x84
	scuPins5 = 0x90

	uart1Pins  = 0xff << 16
	videoInput = 3 << 4 // takes the same pins
)

// ErrPins reports that the pins of UART1 did not change.
var ErrPins = errors.New("hostlink: the UART1 pins are not routed")

// Config configures [Setup].
type Config struct {
	// Bridges says where the registers are.
	Bridges hostbridge.Config
	// Open leaves the bridges as they are, for work on the board from its
	// host. Any host then owns the BMC.
	Open bool
}

// Result is what [Setup] did.
type Result struct {
	// Open says that the bridges were left alone.
	Open bool
	// SCUWasOpen says that a loader or the host left the SCU unlocked.
	SCUWasOpen bool
	// Bridges and Pins are what failed.
	Bridges, Pins error
}

// Setup closes the bridges, routes the pins of UART1 and locks the system
// control unit. It has to run before the network starts, and at every start
// of the BMC: a power loss opens the bridges.
//
// A failure is reported and not fatal, as a BMC that does not start would
// leave the bridge open too.
func Setup(cfg Config) Result {
	r := Result{Open: cfg.Open}
	if !cfg.Open {
		r.Bridges = hostbridge.Close(cfg.Bridges)
	}
	r.Pins = routeUART1(cfg.Bridges.SCU)
	r.SCUWasOpen = cfg.Bridges.SCU.Lock()
	return r
}

func routeUART1(u scu.Unit) error {
	routed := func() bool { return u.Read(scuPins2)&uart1Pins == uart1Pins && u.Read(scuPins5)&videoInput == 0 }
	if routed() {
		return nil
	}
	u.Unlocked(func(w scu.Writer) {
		w.Write(scuPins5, w.Read(scuPins5)&^videoInput)
		w.Write(scuPins2, w.Read(scuPins2)|uart1Pins)
	})
	if !routed() {
		return fmt.Errorf("%w: SCU84=%#08x SCU90=%#08x", ErrPins, u.Read(scuPins2), u.Read(scuPins5))
	}
	return nil
}

// Log writes the result to log.
func (r Result) Log(log *slog.Logger) {
	log = log.With(slog.String(keys.Component, "hostlink"))
	switch {
	case r.Open:
		log.Warn("THE HOST BRIDGES ARE OPEN: the host can read and write all of the BMC. This is a development build")
	case r.Bridges != nil:
		log.Error("a host bridge is open: the host can read or write the BMC", "err", r.Bridges)
	default:
		log.Info("host bridges closed", slog.Bool("scu_was_open", r.SCUWasOpen))
	}
	if r.Pins != nil {
		log.Error("the host has no COM1", "err", r.Pins)
	}
}
