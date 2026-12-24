//go:build tamago

package crash

import (
	"fmt"
	"runtime"
	"runtime/goos"

	tboard "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"
	"github.com/usbarmory/tamago/soc/aspeed/wdt"
	"src.kyanite.computer/core/crashrec"
)

// RegionSize is the part of the board's retained memory that holds the record.
const RegionSize = 64 << 10

var (
	store   *crashrec.Store
	quiesce = func() bool { return true }
)

// Quiesce sets what [Restart] and [Fail] call before the reset, to leave the
// boot flash idle. It must return soon. The other resets, by the watchdog or
// when the runtime exits, do without it.
func Quiesce(fn func() bool) { quiesce = fn }

// Install opens the crash record region, and from then on records what the
// runtime prints into it. It resets the SoC when the runtime exits, which a
// fatal error, an unrecovered panic or an exit of a dependency ends in, so
// that the BMC does not hang until the watchdog expires. Call it as early as
// possible: a crash before it leaves no record.
//
// The returned previous record is gone from the region, report it.
func Install(reset crashrec.Reset) (*crashrec.Store, crashrec.Previous, error) {
	s, prev, err := crashrec.Open(tboard.Retained()[:RegionSize], crashrec.Config{Reset: reset})
	if err != nil {
		return nil, prev, err
	}
	store = s

	tee := NewTee(s.Writer())
	tboard.SetConsoleTee(tee.Put)
	goos.Exit = func(int32) {
		tee.Flush()
		s.Exited()
		Reset()
	}
	return s, prev, nil
}

// Fail records why the supervision tree failed, with the stacks of all
// goroutines to show what it could not stop, and resets the SoC. The
// watchdog would reset the BMC as well once its feeder is gone, only later.
// It does not return.
func Fail(err error) {
	if store != nil {
		store.Exited()
		stacks := make([]byte, RegionSize/2)
		stacks = stacks[:runtime.Stack(stacks, true)]
		w := store.Writer()
		fmt.Fprintf(w, "supervisor failed: %v\n\n", err)
		_, _ = w.Write(stacks)
	}
	quiesce()
	Reset()
}

// Restart resets the SoC through WDT1 as a deliberate restart, which the next
// boot reports as one. It does not return.
func Restart() {
	quiesce()
	if store != nil {
		store.Restart()
	}
	Reset()
}

// Reset resets the SoC through WDT1 within a millisecond and waits for it.
func Reset() {
	tboard.WDT1.Reset(wdt.ResetSoC)
	for { //nolint:revive,staticcheck // park the CPU until the watchdog reset lands
	}
}
