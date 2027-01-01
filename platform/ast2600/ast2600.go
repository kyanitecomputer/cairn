// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

// Package ast2600 runs Cairn on the first Cortex-A7 core of the ASPEED AST2600:
// network, boot flash, watchdog and crash record.
//
// fstart starts the chip. The start code and the memory layout are in TamaGo's
// package of the board, which only the main package can import, so the board
// passes on what the chip needs of it.
package ast2600

import (
	"time"

	soc "github.com/usbarmory/tamago/soc/aspeed/ast2600"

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
	cairn.Idler
	cairn.Commands
} = (*SoC)(nil)

// New returns the chip. It touches no hardware.
func New(cfg Config) *SoC {
	if cfg.MemoryLimit <= 0 {
		cfg.MemoryLimit = 256 << 20
	}
	return &SoC{
		Chip: chip.New(chip.Hardware{
			UART:     soc.UART5,
			Watchdog: soc.WDT1,
			Flash: flashidle.Flash{
				Base: fmcBase, Window: fmcWindow, Filters: true,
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
func (*SoC) Name() string { return "ASPEED " + soc.Model() + " (Cortex-A7)" }

// CPUIdle implements [cairn.Idler].
func (*SoC) CPUIdle() time.Duration { return time.Duration(soc.IdleTime()) }

// takeReset decodes why the BMC started from the reset flags of the SCU and
// of WDT1, then clears them. Call it once per boot, before anything else reads the
// flags. The SCU does not say which watchdog it was.
func takeReset() crashrec.Reset {
	status := soc.ReadResetStatus()
	if soc.WDT1.TimedOut() {
		status |= soc.ResetWDT1
	}
	soc.ClearResetStatus()
	soc.WDT1.ClearTimeout()

	return crash.Cause(status, soc.ResetPowerOn, soc.ResetExternal,
		soc.ResetWDT1|soc.ResetWDT2|soc.ResetWDT3|soc.ResetWDT4, uint32(status))
}
