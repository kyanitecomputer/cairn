// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package flashmap says how the boot flash is divided, a chip of more than 16 MiB
// on CE0 of the FMC.
//
// What starts Cairn is at the start of the chip. With fstart these are its
// bootblock and FFS (the RO and RW slots, the slot state, the optional flash
// log), in the first 16 MiB: that is what 3-byte addressing reaches after a
// reset, and so what the boot ROM and the bootblock can fetch. The rest of the
// chip is erased padding. Cairn keeps its data at the top of the chip, outside
// the slots, as the layout proposed for fstart puts it (fstart-io/fstart
// discussion #679).
//
// Cairn may erase and program the store area and nothing else; the driver
// enforces that, and Check refuses a map in which the store touches the
// firmware.
package flashmap

import (
	"cmp"
	"errors"
	"fmt"

	"src.kyanite.computer/aspeed-go/hal/flash"
)

// EraseSize is the usual erase unit of the store: one 64 KiB sector, which the chip
// erases in 150 ms typically against 50 ms for each of the sixteen 4 KiB
// sectors in it.
const EraseSize = 64 << 10

// Map says how a boot flash is divided. The sizes are in bytes.
type Map struct {
	// Chip is the capacity of the flash.
	Chip int64
	// Firmware is how much of the start belongs to the firmware: everything
	// in the image lies below.
	Firmware int64
	// Store is the size of the store. Scree takes four erase blocks of it for
	// its own nodes, and splits the rest into two halves of a journal.
	Store int64
	// Offset is where the store begins. By default it is at the top.
	Offset int64
	// Erase is the erase unit of the store, 4 KiB or [EraseSize], which is the
	// default. A volume can only be read with the one it was made with.
	Erase int
}

// Area is a named part of the chip.
type Area struct {
	Name string
	flash.Region
}

// Region returns the area cairn writes.
func (m Map) Region() flash.Region {
	if m.Offset != 0 {
		return flash.Region{Base: m.Offset, Size: m.Store}
	}
	return flash.Region{Base: m.Chip - m.Store, Size: m.Store}
}

// EraseUnit returns the erase unit of the store.
func (m Map) EraseUnit() int { return cmp.Or(m.Erase, EraseSize) }

// Areas returns what the firmware owns, and the store.
func (m Map) Areas() []Area {
	return []Area{{"firmware", flash.Region{Size: m.Firmware}}, {"store", m.Region()}}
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
// firmware or another area. Areas are named "firmware" and "store".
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
		lines[i] = fmt.Sprintf("%-8s 0x%07x - 0x%07x (%d KiB)", a.Name, a.Base, a.End(), a.Size>>10)
	}
	return lines
}
