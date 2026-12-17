// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package chipid derives a locally administered MAC address from the unique
// chip ID of the AST2500, for a board whose EEPROM gives none.
package chipid

import "crypto/sha256"

// Unique ID registers of the AST2500 (datasheet SCU150 and SCU154: bits 63:60
// are the ADC compensation value, bits 59:0 the chip unique ID).
const (
	SCUBase = 0x1e6e2000
	RegLow  = SCUBase + 0x150
	RegHigh = SCUBase + 0x154

	idHighMask = 0x0fffffff
)

const domain = "cairn mj11 management mac"

// MAC returns a unicast, locally administered address derived from the chip
// unique ID, given as the contents of SCU150 and SCU154. It is the same on
// every boot of a chip and differs between chips. ok is false when the ID
// reads as all zeros or all ones, which means the register is not populated.
func MAC(low, high uint32) (mac [6]byte, ok bool) {
	high &= idHighMask
	if low == 0 && high == 0 || low == 0xffffffff && high == idHighMask {
		return mac, false
	}
	var in [len(domain) + 8]byte
	n := copy(in[:], domain)
	for i, v := range [2]uint32{high, low} {
		in[n+4*i], in[n+4*i+1], in[n+4*i+2], in[n+4*i+3] = byte(v>>24), byte(v>>16), byte(v>>8), byte(v)
	}
	sum := sha256.Sum256(in[:])
	copy(mac[:], sum[:])
	mac[0] = mac[0]&^0x01 | 0x02
	return mac, true
}
