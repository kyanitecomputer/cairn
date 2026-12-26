// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package bmcdev

import "errors"

// Errors of a power request, besides [ErrPowerUnsupported].
var (
	// ErrPowerBusy refuses a request while another one is carried out.
	// Requests are never queued: one that takes effect late does harm.
	ErrPowerBusy = errors.New("another power action is running")
	// ErrPowerState refuses a request that the host is in the wrong state
	// for, such as a reset while it is off.
	ErrPowerState = errors.New("not possible in the power state of the host")
)

// PowerAction is something that can be done to the power of the host.
type PowerAction uint8

const (
	// ActionOn switches the host on.
	ActionOn PowerAction = iota + 1
	// ActionGracefulOff asks the operating system to shut down.
	ActionGracefulOff
	// ActionForceOff cuts the power.
	ActionForceOff
	// ActionReset resets the host without cutting the power.
	ActionReset
	// ActionCycle cuts the power and switches the host on again.
	ActionCycle
	// ActionNMI sends a non-maskable interrupt.
	ActionNMI
)

// String returns the action in lower case.
func (a PowerAction) String() string {
	switch a {
	case ActionOn:
		return "power on"
	case ActionGracefulOff:
		return "graceful shutdown"
	case ActionForceOff:
		return "force off"
	case ActionReset:
		return "reset"
	case ActionCycle:
		return "power cycle"
	case ActionNMI:
		return "NMI"
	}
	return "unknown power action"
}

// PowerRequest is a power action and who wants it.
type PowerRequest struct {
	Action PowerAction
	// Actor is the account, or "console".
	Actor string
	// Source is the way the request came in, such as "redfish".
	Source string
}
