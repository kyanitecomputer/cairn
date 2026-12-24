// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package store

import (
	"fmt"
	"strings"
	"time"

	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/flashmap"
)

// Report describes the state of the store in the words of the console.
func Report(st Status) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Region:     0x%07x - 0x%07x (%d KiB), above the %d KiB of fstart\n",
		st.Region.Base, st.Region.End(), st.Region.Size>>10, flashmap.FirmwareSize>>10)
	fmt.Fprintf(&b, "Chip:       %s, %d MiB, status register %#02x (%s)\n",
		st.Chip.Name, st.Chip.Size>>20, st.StatusRegister, protection(st))
	fmt.Fprintf(&b, "Geometry:   erase %d KiB, record %d B\n", st.EraseSize>>10, st.WriteUnit)
	switch {
	case !st.Mounted:
		b.WriteString("Volume:     not mounted (store format confirm erases and formats it; reboot to mount)\n")
	case st.Formatted:
		b.WriteString("Volume:     mounted, formatted at this boot (the area was blank)")
	default:
		b.WriteString("Volume:     mounted")
	}
	if st.Mounted {
		fmt.Fprintf(&b, ", in %s\n", st.MountTook.Round(time.Millisecond))
		v := st.Volume
		fmt.Fprintf(&b, "Journal:    %d of %d records used, %d compactions since the format; %d erase blocks\n",
			v.JournalUsedUnits, v.JournalUnits, v.Compactions, v.TotalBlocks)
	}
	b.WriteString(bootLine(st.Boot))
	io := st.IO
	fmt.Fprintf(&b, "Flash I/O:  since boot %d erases, %d programs (%d KiB), %d reads (%d KiB)",
		io.Erases, io.Programs, io.ProgramBytes>>10, io.Reads, io.ReadBytes>>10)
	return b.String()
}

func protection(st Status) string {
	if st.Protected {
		return "block protection bits set: the chip may ignore writes"
	}
	return "no block protection"
}

func bootLine(b BootSum) string {
	switch {
	case b.Err != nil:
		return fmt.Sprintf("Boot area:  not added up: %v\n", b.Err)
	case b.Checks == 0:
		return "Boot area:  not checked yet (store check does it)\n"
	}
	state := "unchanged"
	if b.Changed > 0 {
		state = fmt.Sprintf("CHANGED in %d of the checks", b.Changed)
	}
	return fmt.Sprintf("Boot area:  word sum %#08x of the first %d KiB, %d checks, %s\n",
		b.Sum, flashmap.FirmwareSize>>10, b.Checks, state)
}
