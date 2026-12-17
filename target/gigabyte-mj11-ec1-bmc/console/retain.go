//go:build tamago

package console

import (
	"encoding/binary"
	"fmt"
	"strings"
	"unsafe"

	tboard "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"
	"src.kyanite.computer/core/console"

	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/crash"
)

// The probe locations. The DRAM one follows the crash record in the board's
// retained memory; the SRAM one lies in the on-chip SRAM, which the AST2500
// keeps over resets (datasheet 1.3.12) and which the loader uses for its own
// data, heap and stack.
const (
	probeDRAMOffset = crash.RegionSize
	probeSRAMAddr   = 0x1e726000
	probeSize       = 16
)

var probeMagic = [8]byte{'K', 'Y', 'P', 'R', 'O', 'B', 'E', '1'}

// retainCmd implements retain [probe]: the state of the memory that survives a
// reset, and an experiment that tells which memory a reset and the loader leave
// alone.
func retainCmd(opt Options) console.Command {
	return console.Command{
		Name: "retain",
		Help: "retain [probe] — retained memory: crash record state; probe marks DRAM and SRAM, the next boot shows what survived",
		Run: func(args []string) (string, error) {
			if len(args) == 1 && args[0] == "probe" {
				for _, p := range probes() {
					copy(p.mem, probeMagic[:])
					binary.LittleEndian.PutUint32(p.mem[8:], opt.Crash.Boot())
				}
				return fmt.Sprintf("probes written in boot %d, reboot and run retain", opt.Crash.Boot()), nil
			}
			if len(args) != 0 {
				return "usage: retain [probe]", nil
			}

			var b strings.Builder
			r := tboard.Retained()
			fmt.Fprintf(&b, "retained: %#x, %d KiB, crash record %d KiB, %d bytes of output this boot\n",
				uintptr(unsafe.Pointer(&r[0])), len(r)>>10, crash.RegionSize>>10, opt.Crash.Writer().Len())
			fmt.Fprintf(&b, "boot %d, reset by %s, raw status %#x", opt.Crash.Boot(), resetWords(opt.Crash.Reset()), opt.Crash.Reset().Raw)
			for _, p := range probes() {
				fmt.Fprintf(&b, "\nprobe %-4s ", p.name)
				if [8]byte(p.mem[:8]) != probeMagic {
					b.WriteString("not set, or lost")
					continue
				}
				fmt.Fprintf(&b, "survived: written in boot %d", binary.LittleEndian.Uint32(p.mem[8:]))
			}
			return b.String(), nil
		},
	}
}

type probe struct {
	name string
	mem  []byte
}

func probes() []probe {
	sram := unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(nil), probeSRAMAddr)), probeSize)
	return []probe{
		{"dram", tboard.Retained()[probeDRAMOffset : probeDRAMOffset+probeSize]},
		{"sram", sram},
	}
}
