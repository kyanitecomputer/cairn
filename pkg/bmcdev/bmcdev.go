// Package bmcdev has the words for the power of the host, which the service that
// switches it (package hostpower), its clients and the messages between them
// share.
package bmcdev

import (
	"errors"
	"fmt"
)

// ErrPowerUnsupported refuses an action that this board has no way to do, so that
// a request never reads as done.
var ErrPowerUnsupported = fmt.Errorf("this board cannot do that to its host: %w", errors.ErrUnsupported)

// PowerState enumerates the managed host's power condition.
type PowerState uint8

const (
	// PowerUnknown means the driver has not yet determined the host power
	// state (for example before the first read).
	PowerUnknown PowerState = iota
	// PowerOff means the host is powered down.
	PowerOff
	// PowerOn means the host is powered up.
	PowerOn
	// PoweringOn means the BMC has switched the host on and it is not up yet.
	PoweringOn
	// PoweringOff means the BMC was asked to switch the host off and it is
	// still up.
	PoweringOff
)

// String returns a short human-readable label for the power state.
func (p PowerState) String() string {
	switch p {
	case PowerOff:
		return "off"
	case PowerOn:
		return "on"
	case PoweringOn:
		return "powering on"
	case PoweringOff:
		return "powering off"
	default:
		return "unknown"
	}
}
