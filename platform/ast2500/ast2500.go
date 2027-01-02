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
	"github.com/usbarmory/tamago/soc/aspeed/wdt"

	"src.kyanite.computer/aspeed-go/hal/adc"
	"src.kyanite.computer/aspeed-go/hal/gpio"
	"src.kyanite.computer/aspeed-go/hal/hostbridge"
	"src.kyanite.computer/aspeed-go/hal/pwmtach"
	"src.kyanite.computer/aspeed-go/hal/scu"
	"src.kyanite.computer/aspeed-go/hal/spi"
	"src.kyanite.computer/aspeed-go/reg"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/control"
	"src.kyanite.computer/cairn/pkg/hostconsole"
	"src.kyanite.computer/cairn/pkg/hostpower"
	"src.kyanite.computer/cairn/pkg/indicator"
	"src.kyanite.computer/cairn/platform/ast2500/buses"
	"src.kyanite.computer/cairn/platform/ast2500/chipid"
	"src.kyanite.computer/cairn/platform/ast2500/hostcom"
	"src.kyanite.computer/cairn/platform/ast2500/hostlines"
	"src.kyanite.computer/cairn/platform/ast2500/hostlink"
	"src.kyanite.computer/cairn/platform/ast2500/indicators"
	"src.kyanite.computer/cairn/platform/ast2500/measure"
	"src.kyanite.computer/cairn/platform/internal/chip"
	"src.kyanite.computer/cairn/platform/internal/flashidle"
)

// errMeasured reports a second group for the ADC or the tachometers.
var errMeasured = errors.New("ast2500: another group of sensors has this engine")

// errMask reports a watchdog that would stop the fans when it resets the BMC.
var errMask = errors.New("ast2500: the reset mask of a watchdog cannot be set")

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
	// quarter of what a board with 512 MiB has left.
	MemoryLimit int64
	// OpenBridges leaves the host its ways into the BMC, for development. Any
	// host then owns the BMC.
	OpenBridges bool
	// DriveFans is [measure.PWM] once the fan control was tried on the board.
	// Without it the fans run at full speed.
	DriveFans func(*pwmtach.Controller) measure.Outputs
	// Channels are the I2C buses behind switches.
	Channels []buses.Channel
}

// SoC is the chip.
type SoC struct {
	*chip.Chip

	cfg   Config
	gpios *gpio.Controller // the only one, as its lock covers all pins of a register
	i2c   *buses.Buses
	links hostlink.Result // set by Start

	measured []control.Kind // the engines that Measure started
	fans     fanLab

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
	cairn.PowerMemory
	cairn.Idler
	cairn.Services
	cairn.Commands
} = (*SoC)(nil)

// New returns the chip. It touches no hardware.
func New(cfg Config) *SoC {
	if cfg.MemoryLimit <= 0 {
		cfg.MemoryLimit = 106 << 20
	}
	return &SoC{
		Chip: chip.New(chip.Hardware{
			UART:     soc.UART5,
			Watchdog: soc.WDT1,
			Flash: flashidle.Flash{
				Base: spi.AST2500FMCBase, Window: spi.AST2500FMCWindow, Filters: true,
				Registers: reg.Memory{}, Memory: window{},
			},
			TakeReset: takeReset,
			RNGError:  soc.RNGError,
			SampleRNG: soc.SampleRNG,
		}, chip.Config{
			Retained: cfg.Retained, ConsoleTee: cfg.ConsoleTee,
			WatchdogTimeout: cfg.WatchdogTimeout, MemoryLimit: cfg.MemoryLimit,
		}),
		cfg: cfg, gpios: gpio.New(gpio.DefaultConfig()), i2c: buses.New(cfg.Channels...),
	}
}

// Start implements [cairn.Starter]. The host loses its ways into the BMC before
// the store is read and the network starts.
func (s *SoC) Start() {
	s.Chip.Start()
	s.links = hostlink.Setup(hostlink.Config{Bridges: hostbridge.DefaultConfig(), Open: s.cfg.OpenBridges})
}

// Name implements [cairn.Platform].
func (*SoC) Name() string { return "ASPEED " + soc.Model() + " (ARM1176JZ-S)" }

// MAC implements [cairn.Unique].
func (*SoC) MAC() ([6]byte, bool) {
	return chipid.MAC(reg.Read32(chipid.RegLow), reg.Read32(chipid.RegHigh))
}

// Report implements [cairn.Starter].
func (s *SoC) Report(w io.Writer) {
	s.links.Log(slog.Default())
	s.Chip.Report(w)
}

// CPUIdle implements [cairn.Idler].
func (*SoC) CPUIdle() time.Duration { return time.Duration(soc.IdleTime()) }

// Measure implements [cairn.Measurer]. A group may have channels of the ADC or
// tachometers, but only one group may have each, as starting an engine again
// takes the channels from the first group. Temperatures can be in any.
func (s *SoC) Measure(sensors []control.Sensor, fans []control.Fan) (control.Driver, error) {
	for _, k := range []control.Kind{control.ADC, control.Tach} {
		if !slices.ContainsFunc(sensors, func(d control.Sensor) bool { return d.Kind == k }) {
			continue
		}
		if slices.Contains(s.measured, k) {
			return nil, errMeasured
		}
		s.measured = append(s.measured, k)
	}
	cfg := measure.Config{
		ADC: adc.DefaultConfig(), Tach: pwmtach.DefaultConfig(), Bus: s.i2c.Bus,
		Sensors: sensors, Fans: fans, Log: slog.Default(),
	}
	if len(fans) > 0 && s.cfg.DriveFans != nil {
		if err := sparePWM(); err != nil {
			return nil, err
		}
		cfg.Drive = s.cfg.DriveFans
	}
	d, err := measure.New(cfg)
	if err != nil {
		return nil, err
	}
	if d.Held() {
		return d, nil
	}
	s.BeforeReset(d.Abandon)
	return s.fans.wrap(d, fans), nil
}

// sparePWM makes the watchdogs leave the PWM controller alone. Their resets do not
// touch the pin functions, so a fan whose controller is reset stops until the
// boot loader lets go of its pin. With this it keeps its speed.
func sparePWM() error {
	for _, w := range []*wdt.WDT{soc.WDT1, soc.WDT2, soc.WDT3} {
		mask := w.ResetMask() &^ (1 << wdt.RESET_MASK_PWM)
		w.SetResetMask(mask)
		if got := w.ResetMask(); got != mask {
			return fmt.Errorf("%w: %#x instead of %#x", errMask, got, mask)
		}
	}
	return nil
}

// Host returns the lines to the host.
func (s *SoC) Host(cfg hostlines.Config) cairn.HostLines { return &hostLines{soc: s, cfg: cfg} }

// HostConsole returns the serial console of the host, which is COM1 to it.
func (s *SoC) HostConsole() cairn.HostConsole { return hostCOM{s} }

type hostCOM struct{ soc *SoC }

// Open implements [cairn.HostConsole]. From then on every reset gives the input
// back to the connector first.
func (h hostCOM) Open(received func(data []byte, lost bool)) (hostconsole.Driver, error) {
	d, err := hostcom.Open(received, scu.Unit{}, reg.Memory{})
	if err != nil {
		return nil, err
	}
	h.soc.BeforeReset(func() { _ = d.TakeInput(false) })
	soc.VIC.Register(hostcom.IRQ, d.Interrupt)
	soc.VIC.EnableIRQ(hostcom.IRQ)
	return d, nil
}

// Indicators returns the LEDs and the location button.
func (s *SoC) Indicators(cfg indicators.Config) cairn.Indicators { return leds{s, cfg} }

type leds struct {
	soc *SoC
	cfg indicators.Config
}

// Open implements [cairn.Indicators].
func (l leds) Open() (indicator.Driver, error) { return indicators.Open(l.cfg, l.soc.gpios) }

type hostLines struct {
	soc    *SoC
	cfg    hostlines.Config
	driver *hostlines.Driver // nil before Open, and if it failed
}

// Open implements [cairn.HostLines]. From then on every reset gives the buttons
// back to the front panel first.
func (h *hostLines) Open() (hostpower.Driver, error) {
	d, err := hostlines.Open(h.cfg, h.soc.gpios, scu.Unit{})
	if d == nil {
		return nil, err
	}
	h.soc.BeforeReset(d.Abandon)
	h.driver = d
	return d, err
}
