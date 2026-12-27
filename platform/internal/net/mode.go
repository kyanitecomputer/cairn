// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"fmt"
	"slices"
)

// Mode says which of the two ports carries the management address.
//
// The BMC has one network stack and one address, so one port at a time is the
// management interface. A stack with an address on each port needs
// multi-interface support in lneto, which does not exist yet.
type Mode uint8

// Modes of the management interface, named as in the vendor's SKU
// configuration (Dedicated, Shared, Failover1).
const (
	// ModeDedicated uses the MAC with a PHY, whatever the link.
	ModeDedicated Mode = iota
	// ModeShared uses the MAC on the NC-SI sideband of the host's NIC, whatever
	// the link of that NIC.
	ModeShared
	// ModeFailover uses the dedicated port while its link is up and the shared
	// one while it is not.
	ModeFailover
)

// Ports of the BMC, the indices of [Mode]'s port selection.
const (
	PortDedicated = 0
	PortShared    = 1
)

var modeNames = [...]string{ModeDedicated: "dedicated", ModeShared: "shared", ModeFailover: "failover"}

// ModeNames returns the names of the modes, the values ParseMode takes.
func ModeNames() []string { return slices.Clone(modeNames[:]) }

func (m Mode) String() string {
	if int(m) < len(modeNames) {
		return modeNames[m]
	}
	return fmt.Sprintf("mode %d", uint8(m))
}

// ParseMode returns the mode named s: dedicated, shared or failover.
func ParseMode(s string) (Mode, error) {
	for m, name := range modeNames {
		if name == s {
			return Mode(m), nil
		}
	}
	return 0, fmt.Errorf("net: unknown management interface %q (want dedicated, shared or failover)", s)
}

// PortName names a port index for messages.
func PortName(port int) string {
	if port == PortShared {
		return "shared"
	}
	return "dedicated"
}

// SharedMAC returns the address of the shared port: the SKU's, or, when the
// SKU has none, the dedicated port's with the last byte one higher.
func SharedMAC(dedicated, sku [6]byte) [6]byte {
	if sku != [6]byte{} {
		return sku
	}
	dedicated[5]++
	return dedicated
}

// StackMAC returns the address of the network stack in mode m, given the
// addresses of the two ports. Failover keeps the dedicated address on both
// ports, as the vendor's bonding does, so that a failover does not change the
// address of the BMC.
func (m Mode) StackMAC(dedicated, shared [6]byte) [6]byte {
	if m == ModeShared {
		return shared
	}
	return dedicated
}
