// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

// Package ast2700 runs Cairn on the main cores of the ASPEED AST2700. The
// BootMCU, whose firmware is in the mcu-runtime repository, prepares the memory
// and starts them.
//
// A board imports its TamaGo board package next to this one, which has the start
// code and the memory layout.
package ast2700

import (
	"fmt"
	"io"

	soc "github.com/usbarmory/tamago/soc/aspeed/ast2700"

	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/pollio"
	"src.kyanite.computer/core/watchdog"
)

// Config configures the chip.
type Config struct {
	// MemoryLimit is the soft limit of the heap in bytes. The default is a
	// quarter of the smallest memory that boards have, 1 GiB.
	MemoryLimit int64
}

// SoC is the chip.
type SoC struct {
	cfg Config
	tty io.ReadWriter
}

var _ cairn.Platform = (*SoC)(nil)

// New returns the chip. It touches no hardware.
func New(cfg Config) *SoC {
	if cfg.MemoryLimit <= 0 {
		cfg.MemoryLimit = 256 << 20
	}
	return &SoC{cfg: cfg, tty: pollio.New(uart{})}
}

// uart is UART12, the console of the chip.
type uart struct{}

func (uart) Rx() (byte, bool) { return soc.UART12.Rx() }
func (uart) Write(b []byte)   { soc.UART12.Write(b) }

// Name implements [cairn.Platform].
func (*SoC) Name() string {
	return fmt.Sprintf("ASPEED %s %s (Cortex-A35)", soc.Model(), soc.Revision())
}

// Console implements [cairn.Platform].
func (s *SoC) Console() io.ReadWriter { return s.tty }

// Entropy implements [cairn.Platform].
func (*SoC) Entropy() error { return soc.RNGError() }

// Watchdog implements [cairn.Platform]. There is no driver for it yet.
func (*SoC) Watchdog() watchdog.Timer { return nil }

// MemoryLimit implements [cairn.Platform].
func (s *SoC) MemoryLimit() int64 { return s.cfg.MemoryLimit }

// Fail implements [cairn.Platform]. The BMC stops, as the chip cannot be
// restarted without a driver for its watchdog.
func (*SoC) Fail(err error) { panic(err) }
