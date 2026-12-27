//go:build tamago

package ast2500

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"runtime/goos"
	"time"

	soc "github.com/usbarmory/tamago/soc/aspeed/ast2500"
	"github.com/usbarmory/tamago/soc/aspeed/wdt"

	"src.kyanite.computer/aspeed-go/reg"
	"src.kyanite.computer/cairn/platform/internal/crash"
	"src.kyanite.computer/cairn/platform/internal/flashidle"
	"src.kyanite.computer/core/crashrec"
)

// recordSize is the part of the retained memory that holds the crash record.
const recordSize = 64 << 10

// flash is what [reset] waits for. It exists before any crash, as the crash
// path cannot allocate.
var flash = flashidle.Flash{Registers: reg.Memory{}, Memory: window{}, Watchdog: timer{}}

// window is byte access to the flash window.
type window struct{}

func (window) Read8(addr uint32) uint8 { return reg.Read8(uintptr(addr)) }

func (window) Write8(addr uint32, b uint8) { reg.Write8(uintptr(addr), b) }

// timer is WDT1.
type timer struct{}

func (timer) Start(timeout time.Duration) { soc.WDT1.Start(timeout, wdt.ResetSoC) }

func (timer) Remaining() time.Duration { return soc.WDT1.Remaining() }

// record opens the crash record, and from then on records what the runtime
// prints into it. It resets the SoC when the runtime exits, which a fatal
// error, an unrecovered panic or an exit of a dependency ends in, so that the
// BMC does not hang until the watchdog expires. A crash before it leaves no
// record.
func (s *SoC) record() {
	mem := s.cfg.Retained
	store, prev, err := crashrec.Open(mem[:min(recordSize, len(mem))], crashrec.Config{Reset: takeReset()})
	if err != nil {
		panic(err) // the region is a constant of the board
	}
	s.crash, s.prev = store, prev

	tee := crash.NewTee(store.Writer())
	s.cfg.ConsoleTee(tee.Put)
	goos.Exit = func(int32) {
		tee.Flush()
		store.Exited()
		reset()
	}
}

// Report implements [cairn.Starter].
func (s *SoC) Report(w io.Writer) {
	s.links.Log(slog.Default())
	s.crash.Report(context.Background(), slog.Default(), w, s.prev)
	s.prev = crashrec.Previous{}
}

// Fail implements [cairn.Platform]. It records the stacks of all goroutines, to
// show what the supervisor could not stop, and resets the SoC. The watchdog
// would do that as well once its feeder is gone, only later.
func (s *SoC) Fail(err error) {
	s.crash.Exited()
	stacks := make([]byte, recordSize/2)
	stacks = stacks[:runtime.Stack(stacks, true)]
	w := s.crash.Writer()
	fmt.Fprintf(w, "supervisor failed: %v\n\n", err)
	_, _ = w.Write(stacks)
	reset()
}

// Restart implements [cairn.Restarter]. The next boot reports it as deliberate.
func (s *SoC) Restart() {
	s.crash.Restart()
	reset()
}

// reset leaves the boot flash idle, resets the SoC through WDT1 and waits for
// it. An erase that runs delays the reset by a second at most, a chip that hangs
// by three. Every reset cairn makes comes through here, as a boot from a busy
// chip may hang for good.
func reset() {
	flash.Wait()
	soc.WDT1.Reset(wdt.ResetSoC)
	for { //nolint:revive,staticcheck // park the CPU until the watchdog reset lands
	}
}

// takeReset decodes why the BMC started from the reset flags of the SCU and
// of WDT1, then clears them so that the next reset shows only its own cause.
// Call it once per boot, before anything else reads the flags.
//
// The power-on flag outranks the others: Cairn clears the flags on every boot,
// so it is only still set on the first boot after power-on, where fstart's own
// SoC reset through WDT3 (SCU3C bit 4) shows up next to it.
func takeReset() crashrec.Reset {
	status := soc.ReadResetStatus()
	wdt1 := soc.WDT1.TimedOut()
	soc.ClearResetStatus()
	soc.WDT1.ClearTimeout()

	if wdt1 {
		status |= soc.ResetWDT1
	}
	const watchdogs = soc.ResetWDT1 | soc.ResetWDT2 | soc.ResetWDT3
	r := crashrec.Reset{Raw: uint32(status)}
	switch {
	case status&soc.ResetPowerOn != 0:
		r.Reason, r.Source = crashrec.ReasonPowerOn, soc.ResetPowerOn.String()
	case status&soc.ResetExternal != 0:
		r.Reason, r.Source = crashrec.ReasonExternal, soc.ResetExternal.String()
	case status&watchdogs != 0:
		r.Reason, r.Source = crashrec.ReasonWatchdog, (status & watchdogs).String()
	}
	return r
}

// resetWords describes why the BMC started.
func resetWords(r crashrec.Reset) string {
	if r.Source == "" {
		return r.Reason.String()
	}
	return fmt.Sprintf("%s (%s)", r.Reason, r.Source)
}
