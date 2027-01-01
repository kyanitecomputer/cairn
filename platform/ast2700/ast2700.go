// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

// Package ast2700 runs Cairn on the main cores of the ASPEED AST2700. The
// BootMCU, whose firmware is in the mcu-runtime repository, prepares the memory
// and starts them.
//
// The start code and the memory layout are in TamaGo's package of the board,
// which only the main package can import, so the board passes on what the chip
// needs of it.
package ast2700

import (
	"fmt"
	"time"

	soc "github.com/usbarmory/tamago/soc/aspeed/ast2700"

	"src.kyanite.computer/aspeed-go/hal/spi"
	"src.kyanite.computer/aspeed-go/reg"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/platform/internal/chip"
	"src.kyanite.computer/cairn/platform/internal/crash"
	"src.kyanite.computer/cairn/platform/internal/flashidle"
	"src.kyanite.computer/core/crashrec"
)

// Config configures the chip.
type Config struct {
	// DMA is memory that the CPU does not cache, for the MACs.
	DMA []byte
	// Retained is memory that survives a reset, for the crash record.
	Retained []byte
	// ConsoleTee makes the runtime pass on everything it prints.
	ConsoleTee func(func(byte))
	// WatchdogTimeout is how long the BMC may stand still. The default is
	// 30 s.
	WatchdogTimeout time.Duration
	// MemoryLimit is the soft limit of the heap in bytes. The default is a
	// quarter of the smallest memory that boards have, 1 GiB.
	MemoryLimit int64
}

// SoC is the chip.
type SoC struct {
	*chip.Chip

	cfg Config
}

var _ interface {
	cairn.Platform
	cairn.Starter
	cairn.Restarter
	cairn.Vitals
	cairn.PowerMemory
	cairn.Commands
} = (*SoC)(nil)

// New returns the chip. It touches no hardware.
func New(cfg Config) *SoC {
	if cfg.MemoryLimit <= 0 {
		cfg.MemoryLimit = 256 << 20
	}
	return &SoC{
		Chip: chip.New(chip.Hardware{
			UART:     soc.UART12,
			Watchdog: soc.WDT0,
			Flash: flashidle.Flash{
				Base: spi.AST2700FMCBase, Registers: reg.Memory{}, Memory: window{},
			},
			TakeReset: takeReset,
			RNGError:  soc.RNGError,
			SampleRNG: soc.SampleRNG,
		}, chip.Config{
			Retained: cfg.Retained, ConsoleTee: cfg.ConsoleTee,
			WatchdogTimeout: cfg.WatchdogTimeout, MemoryLimit: cfg.MemoryLimit,
		}),
		cfg: cfg,
	}
}

// Name implements [cairn.Platform].
func (*SoC) Name() string {
	return fmt.Sprintf("ASPEED %s %s (Cortex-A35)", soc.Model(), soc.Revision())
}

// takeReset decodes why the BMC started from the reset flags of the SCU and
// of WDT0, then clears them. Call it once per boot, before anything else reads the
// flags. The raw status has the flags of the pins in its lower and those of the
// watchdogs in its upper half.
func takeReset() crashrec.Reset {
	status := soc.ReadResetStatus()
	if soc.WDT0.TimedOut() {
		status |= soc.ResetWDT0
	}
	soc.ClearResetStatus()
	soc.WDT0.ClearTimeout()

	return crash.Cause(status, soc.ResetPowerOn, soc.ResetExternal,
		soc.ResetWDT0|soc.ResetWDT1|soc.ResetWDT2|soc.ResetWDT3, uint32(status)|uint32(status>>32)<<16)
}
