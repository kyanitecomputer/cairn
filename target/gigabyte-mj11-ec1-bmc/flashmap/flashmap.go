// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package flashmap is the layout of the boot flash of the MJ11-EC1 BMC, the
// 64 MiB MT25QL512ABB on CE0 of the FMC.
//
// fstart builds the image padded to the whole chip. Its bootblock and FFS (the
// RO and RW slots, the slot state, the optional flash log) lie in the first
// 16 MiB, which is what 3-byte addressing reaches after a reset and so what
// the boot ROM and the bootblock can fetch. The rest of the chip is erased
// padding. Cairn keeps its data at the top of the chip, outside the slots, as
// the layout proposed for fstart puts it (fstart-io/fstart discussion #679).
//
// Cairn may erase and program the store area and nothing else; the driver
// enforces that, and Check refuses a map in which the store touches the
// firmware.
package flashmap

import (
	"errors"
	"fmt"

	"src.kyanite.computer/aspeed-go/hal/flash"
)

// The layout of the chip.
const (
	// ChipSize is the capacity of the boot flash.
	ChipSize = 64 << 20

	// FirmwareSize is how much of the start of the chip fstart owns:
	// everything it puts in the image lies below this offset.
	FirmwareSize = 16 << 20

	// EraseSize is the erase unit of the store: one 64 KiB sector, which the
	// chip erases in 150 ms typically against 50 ms for each of the sixteen
	// 4 KiB sectors in it.
	EraseSize = 64 << 10

	// StoreSize is the size of the store area, 32 erase blocks. Scree takes
	// four of them for its own nodes, and splits the rest into two journal
	// halves of 14 blocks, each of which holds 224 records of 4 KiB.
	StoreSize = 2 << 20

	// StoreBase is the offset of the store area, at the top of the chip.
	StoreBase = ChipSize - StoreSize
)

// Area is a named part of the chip.
type Area struct {
	Name string
	flash.Region
}

// Areas returns the areas of the board: what fstart owns, and the store.
func Areas() []Area {
	return []Area{
		{"fstart", flash.Region{Base: 0, Size: FirmwareSize}},
		{"store", flash.Region{Base: StoreBase, Size: StoreSize}},
	}
}

// Store returns the area cairn writes.
func Store() flash.Region {
	return flash.Region{Base: StoreBase, Size: StoreSize}
}

// Errors returned by Check.
var (
	// ErrLayout reports an area that does not fit the chip, is not on erase
	// blocks, or overlaps another.
	ErrLayout = errors.New("flashmap: invalid layout")
	// ErrFirmware reports a store area that touches the firmware.
	ErrFirmware = errors.New("flashmap: the store overlaps the firmware")
)

// Check verifies that the areas lie in a chip of chip bytes, that the store is
// on erase blocks of eraseSize bytes, and that nothing overlaps the
// firmware or another area. Areas are named "fstart" and "store".
func Check(areas []Area, chip int64, eraseSize int64) error {
	for i, a := range areas {
		if a.Empty() || a.End() > chip {
			return fmt.Errorf("%w: %s %#x+%#x does not fit the %#x byte chip", ErrLayout, a.Name, a.Base, a.Size, chip)
		}
		for _, b := range areas[:i] {
			if !a.Overlaps(b.Region) {
				continue
			}
			if a.Name == "store" || b.Name == "store" {
				return fmt.Errorf("%w: %s %#x+%#x overlaps %s %#x+%#x", ErrFirmware, a.Name, a.Base, a.Size, b.Name, b.Base, b.Size)
			}
			return fmt.Errorf("%w: %s overlaps %s", ErrLayout, a.Name, b.Name)
		}
		if a.Name == "store" && (a.Base%eraseSize != 0 || a.Size%eraseSize != 0) {
			return fmt.Errorf("%w: store %#x+%#x is not on %d byte erase blocks", ErrLayout, a.Base, a.Size, eraseSize)
		}
	}
	return nil
}

// Describe lists the areas, one per line, for the boot log and the console.
func Describe(areas []Area) []string {
	lines := make([]string, len(areas))
	for i, a := range areas {
		lines[i] = fmt.Sprintf("%-7s 0x%07x - 0x%07x (%d KiB)", a.Name, a.Base, a.End(), a.Size>>10)
	}
	return lines
}
