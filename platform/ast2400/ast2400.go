// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

// Package ast2400 is the ASPEED AST2400 and the AST1250, its variant without
// graphics: network, boot flash, watchdog and crash record.
//
// fstart starts the chip. The start code and the memory layout are in TamaGo's
// package of the board, which only the main package can import, so the board
// passes on what the chip needs of it.
package ast2400

import (
	"time"

	soc "github.com/usbarmory/tamago/soc/aspeed/ast2400"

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
	// MemoryLimit is the soft limit of the heap in bytes. The default is
	// for a board with 128 MiB.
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
	cairn.Idler
	cairn.Commands
} = (*SoC)(nil)

// New returns the chip. It touches no hardware.
func New(cfg Config) *SoC {
	if cfg.MemoryLimit <= 0 {
		cfg.MemoryLimit = 64 << 20
	}
	return &SoC{
		Chip: chip.New(chip.Hardware{
			UART:     soc.UART5,
			Watchdog: soc.WDT1,
			// The controller is the one of the AST2500 without its filters.
			Flash: flashidle.Flash{
				Base: spi.AST2500FMCBase, Window: spi.AST2500FMCWindow,
				Registers: reg.Memory{}, Memory: window{},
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
func (*SoC) Name() string { return "ASPEED " + soc.Model() + " (ARM926EJ-S)" }

// CPUIdle implements [cairn.Idler].
func (*SoC) CPUIdle() time.Duration { return time.Duration(soc.IdleTime()) }

// takeReset decodes why the BMC started from the reset flags of the SCU and
// of WDT1, then clears them. Call it once per boot, before anything else reads the
// flags. The SCU does not say which watchdog it was.
func takeReset() crashrec.Reset {
	status := soc.ReadResetStatus()
	if soc.WDT1.TimedOut() {
		status |= soc.ResetWDT
	}
	soc.ClearResetStatus()
	soc.WDT1.ClearTimeout()

	return crash.Cause(status, soc.ResetPowerOn, soc.ResetExternal, soc.ResetWDT, uint32(status))
}
