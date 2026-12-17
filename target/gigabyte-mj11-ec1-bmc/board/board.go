// Gigabyte MJ11-EC1 BMC board identity for cairn.
//
// Hardware bring-up is the TamaGo board package, imported for its side
// effects below: it installs the runtime hooks (runtime/goos.Hwinit1, Printk,
// RamSize) via //go:linkname. The loader (fstart) has already trained DRAM
// and configured the UART5 console. This package only adds the platform
// identity used by the target's main for banners and inventory, and
// re-exports the peripherals it needs.
//
// This package is only meant to be used with
// GOOS=tamago GOARCH=arm GOARM=6,softfloat.

//go:build tamago

package board

import (
	tboard "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"
	"github.com/usbarmory/tamago/soc/aspeed/ast2500"
	"src.kyanite.computer/aspeed-go/reg"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/chipid"
	"src.kyanite.computer/core/crashrec"
)

// Model returns the human-readable board model identifier.
func Model() string { return "Gigabyte MJ11-EC1 BMC" }

// SOC returns the human-readable SoC identifier, with the silicon revision.
func SOC() string { return ast2500.Model() + " (ARM1176JZ-S, ARMv6)" }

// DMA returns uncached memory for DMA engines, see the TamaGo board package.
func DMA() []byte { return tboard.DMA() }

// ChipID returns the contents of the unique chip ID registers SCU150 and
// SCU154 (AST2500 datasheet).
func ChipID() (low, high uint32) {
	return reg.Read32(chipid.RegLow), reg.Read32(chipid.RegHigh)
}

// Peripheral instances of the TamaGo board package.
var (
	ARM  = tboard.ARM
	VIC  = tboard.VIC
	WDT1 = tboard.WDT1
)

// Console writes straight to the UART5 console, past the runtime's output
// hook, so that the output of the logger is not mistaken for crash output.
var Console consoleWriter

type consoleWriter struct{}

func (consoleWriter) Write(p []byte) (int, error) {
	tboard.UART5.Write(p)
	return len(p), nil
}

// TakeReset decodes why the BMC started from the reset flags of the SCU and
// of WDT1, then clears them so that the next reset shows only its own cause.
// Call it once per boot, before anything else reads the flags.
//
// The power-on flag outranks the others: Cairn clears the flags on every boot,
// so it is only still set on the first boot after power-on, where fstart's own
// SoC reset through WDT3 (SCU3C bit 4) shows up next to it.
func TakeReset() crashrec.Reset {
	status := ast2500.ReadResetStatus()
	wdt1 := tboard.WDT1.TimedOut()
	ast2500.ClearResetStatus()
	tboard.WDT1.ClearTimeout()

	if wdt1 {
		status |= ast2500.ResetWDT1
	}
	const watchdogs = ast2500.ResetWDT1 | ast2500.ResetWDT2 | ast2500.ResetWDT3
	r := crashrec.Reset{Raw: uint32(status)}
	switch {
	case status&ast2500.ResetPowerOn != 0:
		r.Reason, r.Source = crashrec.ReasonPowerOn, ast2500.ResetPowerOn.String()
	case status&ast2500.ResetExternal != 0:
		r.Reason, r.Source = crashrec.ReasonExternal, ast2500.ResetExternal.String()
	case status&watchdogs != 0:
		r.Reason, r.Source = crashrec.ReasonWatchdog, (status & watchdogs).String()
	}
	return r
}
