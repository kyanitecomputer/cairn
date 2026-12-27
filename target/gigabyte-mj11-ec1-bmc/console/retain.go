//go:build tamago

package console

import (
	"fmt"
	"strings"
	"unsafe"

	tboard "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"
	"src.kyanite.computer/core/console"

	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/crash"
)

// retainCmd implements retain: the state of the memory that survives a reset.
func retainCmd(opt Options) console.Command {
	return console.Command{
		Name: "retain",
		Help: "retain — retained memory: state of the crash record",
		Run: func(args []string) (string, error) {
			if len(args) != 0 {
				return "usage: retain", nil
			}

			var b strings.Builder
			r := tboard.Retained()
			fmt.Fprintf(&b, "retained: %#x, %d KiB, crash record %d KiB, %d bytes of output this boot\n",
				uintptr(unsafe.Pointer(&r[0])), len(r)>>10, crash.RegionSize>>10, opt.Crash.Writer().Len())
			fmt.Fprintf(&b, "boot %d, reset by %s, raw status %#x", opt.Crash.Boot(), resetWords(opt.Crash.Reset()), opt.Crash.Reset().Raw)
			return b.String(), nil
		},
	}
}
