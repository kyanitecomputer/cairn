// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

// Package ast2500 is the ASPEED AST2500 for boards that have one: network, boot
// flash, watchdog, crash record, sensors and the host's ways into the BMC.
//
// fstart starts the chip. The start code and the memory layout are in TamaGo's
// package of the board, which only the main package can import, so the board
// passes on what the chip needs of it.
package ast2500

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	soc "github.com/usbarmory/tamago/soc/aspeed/ast2500"

	"src.kyanite.computer/aspeed-go/hal/adc"
	"src.kyanite.computer/aspeed-go/hal/gpio"
	"src.kyanite.computer/aspeed-go/hal/hostbridge"
	"src.kyanite.computer/aspeed-go/hal/pwmtach"
	"src.kyanite.computer/aspeed-go/reg"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/chassis"
	"src.kyanite.computer/cairn/pkg/control"
	"src.kyanite.computer/cairn/pkg/pollio"
	"src.kyanite.computer/cairn/platform/ast2500/chipid"
	"src.kyanite.computer/cairn/platform/ast2500/hostlink"
	"src.kyanite.computer/cairn/platform/ast2500/measure"
	"src.kyanite.computer/cairn/platform/internal/watchdog"
	"src.kyanite.computer/core/crashrec"
	corewatchdog "src.kyanite.computer/core/watchdog"
)

// errMeasured reports a second group for the ADC or the tachometers.
var errMeasured = errors.New("ast2500: another group of sensors has this engine")

// Config configures the chip.
type Config struct {
	// DMA is memory that the CPU does not cache, for the MACs.
	DMA []byte
	// Retained is memory that survives a reset, for the crash record.
	Retained []byte
	// ConsoleTee makes the runtime pass on everything it prints.
	ConsoleTee func(func(byte))
	// WatchdogTimeout is how long the BMC may stand still. The default is
	// [watchdog.DefaultTimeout].
	WatchdogTimeout time.Duration
	// MemoryLimit is the soft limit of the heap in bytes. The default is a
	// quarter of what a board with 512 MiB has left.
	MemoryLimit int64
	// OpenBridges leaves the host its ways into the BMC, for development. Any
	// host then owns the BMC.
	OpenBridges bool
}

// SoC is the chip.
type SoC struct {
	cfg   Config
	tty   io.ReadWriter
	gpios *gpio.Controller // the only one, as its lock covers all pins of a register

	// Set by Start.
	dog   *watchdog.Timer
	links hostlink.Result
	crash *crashrec.Store
	prev  crashrec.Previous

	measured []control.Kind // the engines that Measure started

	// irqUp is set once interrupts are served. The CPU cannot wake from a
	// sleep before.
	irqUp atomic.Bool
}

var _ interface {
	cairn.Platform
	cairn.Starter
	cairn.Restarter
	cairn.Measurer
	cairn.Unique
	cairn.Vitals
	cairn.Services
	cairn.Commands
} = (*SoC)(nil)

// New returns the chip. It touches no hardware.
func New(cfg Config) *SoC {
	if cfg.WatchdogTimeout <= 0 {
		cfg.WatchdogTimeout = watchdog.DefaultTimeout
	}
	if cfg.MemoryLimit <= 0 {
		cfg.MemoryLimit = 106 << 20
	}
	return &SoC{cfg: cfg, tty: pollio.New(uart{}), gpios: gpio.New(gpio.DefaultConfig())}
}

// uart is UART5, the console of the chip. Writing to it goes past the runtime's
// output, so that the log is not mistaken for the output of a crash.
type uart struct{}

func (uart) Rx() (byte, bool) { return soc.UART5.Rx() }
func (uart) Write(b []byte)   { soc.UART5.Write(b) }

// Start implements [cairn.Starter]. The watchdog is armed first, so that a hang
// during the boot is caught, and the crash record next, so that a crash during
// it is kept. The host loses its ways into the BMC before the store is read and
// the network starts.
func (s *SoC) Start() {
	s.dog = watchdog.Arm(soc.WDT1, s.cfg.WatchdogTimeout)
	s.record()
	s.links = hostlink.Setup(hostlink.Config{Bridges: hostbridge.DefaultConfig(), Open: s.cfg.OpenBridges})
}

// Name implements [cairn.Platform].
func (*SoC) Name() string { return "ASPEED " + soc.Model() + " (ARM1176JZ-S)" }

// Console implements [cairn.Platform].
func (s *SoC) Console() io.ReadWriter { return s.tty }

// Entropy implements [cairn.Platform].
func (*SoC) Entropy() error { return soc.RNGError() }

// Watchdog implements [cairn.Platform].
func (s *SoC) Watchdog() corewatchdog.Timer { return s.dog }

// MemoryLimit implements [cairn.Platform].
func (s *SoC) MemoryLimit() int64 { return s.cfg.MemoryLimit }

// MAC implements [cairn.Unique].
func (*SoC) MAC() ([6]byte, bool) {
	return chipid.MAC(reg.Read32(chipid.RegLow), reg.Read32(chipid.RegHigh))
}

// Boot implements [cairn.Vitals].
func (s *SoC) Boot() string {
	return fmt.Sprintf("#%d, reset by %s", s.crash.Boot(), resetWords(s.crash.Reset()))
}

// CPUIdle implements [cairn.Vitals].
func (*SoC) CPUIdle() time.Duration { return time.Duration(soc.IdleTime()) }

// Measure implements [cairn.Measurer]. A group may have channels of the ADC or
// tachometers, but only one group may have each, as starting an engine again
// takes the channels from the first group.
func (s *SoC) Measure(sensors []control.Sensor) (control.Driver, error) {
	for _, k := range []control.Kind{control.ADC, control.Tach} {
		if !slices.ContainsFunc(sensors, func(d control.Sensor) bool { return d.Kind == k }) {
			continue
		}
		if slices.Contains(s.measured, k) {
			return nil, errMeasured
		}
		s.measured = append(s.measured, k)
	}
	return measure.New(measure.Config{ADC: adc.DefaultConfig(), Tach: pwmtach.DefaultConfig(), Sensors: sensors, Log: slog.Default()})
}

// Host returns the host of a board on which powerGood is high while the
// supplies of the host are up. It can only be watched.
func (s *SoC) Host(model string, powerGood gpio.Pin) *chassis.Driver {
	cfg := chassis.DefaultConfig()
	cfg.Model = model
	line, err := s.gpios.Line(powerGood)
	if err != nil {
		panic(err) // the pin is a constant of the board
	}
	cfg.PowerGood = line
	d, err := chassis.New(cfg)
	if err != nil {
		panic(err) // the configuration is made here
	}
	return d
}
