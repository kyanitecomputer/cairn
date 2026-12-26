// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package flashidle leaves the boot flash idle before a reset of the BMC.
//
// The SoC boots from the chip that also holds the configuration store, and a
// chip that erases or programs answers no reads: a CPU that leaves reset
// meanwhile executes whatever the bus returns, and may never come back. WDT3,
// which guards the start of the boot, does not help. It restarts the CPU
// once, in the wrong address mode, and is off after that.
//
// The wait runs on a crash path. It takes no lock, allocates nothing, lets no
// other goroutine run and drives the flash controller itself, in whatever state
// the crash left it.
package flashidle

import (
	"time"

	"src.kyanite.computer/aspeed-go/hal/spi"
)

// MaxErase is the longest the chip takes for an erase of 64 KiB (MT25QL512ABB
// datasheet, tSE). A program takes 1.8 ms.
const MaxErase = time.Second

const (
	// limit is what the watchdog is armed with for the wait. It is longer
	// than MaxErase, so a wait that crashes also ends in a reset with an
	// idle chip.
	limit = 4 * time.Second
	// waitErase bounds the wait for the erase, waitReset the one for the
	// software reset of a chip that is still busy then.
	waitErase = 2 * MaxErase
	waitReset = time.Second
	// resetRecovery is longer than the chip needs after a software reset
	// before it may be selected (tSHSL3).
	resetRecovery = 100 * time.Microsecond
)

// Registers of the AST2500 firmware SPI controller.
const (
	ceType     = spi.AST2500FMCBase + 0x00
	ce0Control = spi.AST2500FMCBase + 0x10
	dmaControl = spi.AST2500FMCBase + 0x80
	cmdFilter  = spi.AST2500FMCBase + 0xa0
	addrFilter = spi.AST2500FMCBase + 0xa4

	ce0WriteEnable = 1 << 16
	userMode       = 0x3
	deselect       = 1 << 2 // raises CE#, which ends a command
	cmdFilterOn    = 1 << 0
	addrFiltersOn  = 0x2aa // the enable bits of the five address filters
)

// Commands of the chip.
const (
	opReadStatus  = 0x05
	opResetEnable = 0x66
	opReset       = 0x99

	statusWIP = 1 << 0
)

// Watchdog is the timer that resets the BMC. It is also the clock of the wait,
// as it runs without the runtime.
type Watchdog interface {
	// Start arms it, or arms it anew, to reset the SoC after timeout.
	Start(timeout time.Duration)
	// Remaining returns the time left until then.
	Remaining() time.Duration
}

// Flash is the boot flash, on CE0 of the firmware SPI controller.
type Flash struct {
	Registers spi.Registers
	Memory    spi.Memory
	Watchdog  Watchdog
}

// Result is how a wait ended.
type Result int

const (
	// Idle means that the chip finished what it did.
	Idle Result = iota
	// Aborted means that the chip was still busy after twice the time an
	// erase may take, and that a software reset stopped it. The block it
	// worked on is then as after a power loss.
	Aborted
	// Unknown means that the controller executes no commands. The wait was
	// as long as for a busy chip.
	Unknown
	// Busy means that the software reset did not help either.
	Busy
)

// Wait arms the watchdog for 4 s and returns once the chip is idle, after 3 s
// at the latest. The caller has to reset the BMC, as the flash driver cannot go
// on from here.
func (f *Flash) Wait() Result {
	f.Watchdog.Start(limit)
	commands := f.takeOver()
	for !commands || f.busy() {
		if f.Watchdog.Remaining() > limit-waitErase {
			continue
		}
		if !commands {
			return Unknown
		}
		return f.reset()
	}
	return Idle
}

// takeOver ends the command and the DMA the driver may be in, and reports
// whether the controller executes commands.
func (f *Flash) takeOver() bool {
	r := f.Registers
	r.Write(dmaControl, 0)
	r.Write(ce0Control, userMode|deselect)
	r.Write(ceType, r.Read(ceType)|ce0WriteEnable)
	return r.Read(ceType)&ce0WriteEnable != 0 &&
		r.Read(cmdFilter)&cmdFilterOn == 0 &&
		r.Read(addrFilter)&addrFiltersOn == 0
}

func (f *Flash) reset() Result {
	f.selectChip()
	f.Memory.Write8(spi.AST2500FMCWindow, opResetEnable)
	f.deselectChip()
	f.selectChip()
	f.Memory.Write8(spi.AST2500FMCWindow, opReset)
	f.deselectChip()
	recovered := f.Watchdog.Remaining() - resetRecovery
	for f.Watchdog.Remaining() > recovered {
		continue
	}
	for f.busy() {
		if f.Watchdog.Remaining() <= limit-waitErase-waitReset {
			return Busy
		}
	}
	return Aborted
}

func (f *Flash) busy() bool {
	f.selectChip()
	f.Memory.Write8(spi.AST2500FMCWindow, opReadStatus)
	status := f.Memory.Read8(spi.AST2500FMCWindow)
	f.deselectChip()
	return status&statusWIP != 0
}

func (f *Flash) selectChip() {
	f.Registers.Write(ce0Control, userMode)
	_ = f.Registers.Read(ce0Control)
}

func (f *Flash) deselectChip() {
	f.Registers.Write(ce0Control, userMode|deselect)
	_ = f.Registers.Read(ce0Control)
}
