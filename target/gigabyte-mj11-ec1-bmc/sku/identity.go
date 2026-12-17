// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package sku

import (
	"io"
	"strings"
)

// Source says where an address came from.
type Source string

// Address sources.
const (
	// FromSKU is an address from the SKU EEPROM.
	FromSKU Source = "SKU EEPROM"
	// FromFallback is the target's built-in locally administered address,
	// used when the EEPROM gave none.
	FromFallback Source = "fallback"
)

// Identity is what boot learned about the board from its SKU EEPROM. It never
// fails: when the EEPROM cannot be read the addresses are the fallback.
type Identity struct {
	// Info is the parsed image; it is the zero value when Err is set.
	Info Info
	// Err is why the EEPROM gave no identity, if it did not.
	Err error
	// MAC1 is the address of MAC1, the NC-SI port; zero when the SKU has none.
	MAC1 [6]byte
	// MAC2 is the address of MAC2, the dedicated RGMII port; zero when the
	// SKU has none.
	MAC2 [6]byte
	// Mgmt is the management port address to use unless the operator
	// configured one, and MgmtSource says where it came from.
	Mgmt       [6]byte
	MgmtSource Source
}

// Load reads the SKU image from r and decides the management address, which
// is the dedicated port's. fallback must be a locally administered address.
// A nil r stands for an EEPROM that could not be opened, with err the reason.
func Load(r io.ReaderAt, err error, fallback [6]byte) Identity {
	id := Identity{Mgmt: fallback, MgmtSource: FromFallback, Err: err}
	if r != nil && err == nil {
		id.Info, id.Err = Read(r)
	}
	if id.Err != nil {
		return id
	}
	id.MAC1, id.MAC2 = id.Info.MAC1(), id.Info.MAC2()
	if id.Info.Dedicated.Valid() {
		id.Mgmt, id.MgmtSource = id.MAC2, FromSKU
	}
	return id
}

// FormatMAC returns mac as six colon separated lower case hex pairs.
func FormatMAC(mac [6]byte) string {
	const digits = "0123456789abcdef"
	var b strings.Builder
	for i, v := range mac {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteByte(digits[v>>4])
		b.WriteByte(digits[v&0xf])
	}
	return b.String()
}
