// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2500

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"time"

	"src.kyanite.computer/aspeed-go/hal/spi"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/platform/internal/flashmap"
	"src.kyanite.computer/cairn/platform/internal/store"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/operator"
	"src.kyanite.computer/core/telemetry/keys"
)

// FlashMap says how the boot flash is divided.
type FlashMap = flashmap.Map

// Flash is the store at the top of the boot flash, on chip select 0 of the FMC.
// The flash of the host is on other controllers, which it cannot reach.
type Flash struct {
	soc   *SoC
	cfg   FlashMap
	store *store.Store // nil if the flash did not come up
}

var _ interface {
	cairn.Store
	cairn.Services
	cairn.Commands
} = (*Flash)(nil)

// Flash returns the store on a boot flash that is divided as m says.
func (s *SoC) Flash(m FlashMap) *Flash { return &Flash{soc: s, cfg: m} }

// Open implements [cairn.Store]. It formats the area if it is blank.
func (f *Flash) Open() (*cfgstore.Store, error) {
	attrs := slog.String(keys.Component, "store")
	for _, line := range flashmap.Describe(f.cfg.Areas()) {
		slog.Info("flash map: "+line, attrs)
	}
	fmc, err := spi.NewFMC(spi.DefaultFMCConfig())
	if err != nil {
		return nil, err
	}
	bus, err := fmc.Device(0)
	if err != nil {
		return nil, err
	}
	cfg := store.DefaultConfig(f.cfg)
	cfg.Bus = bus
	// Only before the services run: later a kick for each write would keep a
	// BMC alive whose supervisor stands still.
	cfg.Tick = func() {
		if !f.soc.irqUp.Load() {
			f.soc.dog.Kick()
		}
	}
	cfg.WatchdogLeft = f.soc.dog.Remaining
	cfg.Sleep = f.soc.sleep
	cfg.Checksum = bus.Checksum
	s, err := store.Attach(cfg)
	if err != nil {
		return nil, err
	}
	f.store = s
	st := s.Status()
	slog.Info("store: boot flash identified", attrs,
		"chip", st.Chip.Name, "status_register", st.StatusRegister, "block_protected", st.Protected)
	if err := s.Mount(); err != nil {
		return nil, err
	}
	st = s.Status()
	slog.Info("store: configuration volume ready", attrs,
		"formatted", st.Formatted, "took", st.MountTook.Round(time.Millisecond),
		"records", st.Volume.JournalUsedUnits, "compactions", st.Volume.Compactions)
	return s.KV(), nil
}

// sleep waits for the flash. It spins until interrupts are served, which is the
// case while the store is opened.
func (s *SoC) sleep(d time.Duration) {
	if s.irqUp.Load() {
		time.Sleep(d)
		return
	}
	for end := time.Now().Add(d); time.Now().Before(end); {
		runtime.Gosched()
	}
}

// Services implements [cairn.Services].
func (f *Flash) Services() []operator.Service {
	if f.store == nil {
		return nil
	}
	return []operator.Service{operator.Permanent(f.store.Service(store.ServiceConfig{}))}
}

// Commands implements [cairn.Commands].
func (f *Flash) Commands() []console.Command {
	const usage = "usage: store [status] | check | format confirm"
	return []console.Command{{
		Name: "store",
		Help: "store [status|check|format confirm] — flash store: region, chip, journal; check sums the boot area; format erases an unmountable volume",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"status", "check", "format"}
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			if f.store == nil {
				return "", errors.New("the boot flash did not come up, see: show state")
			}
			switch strings.Join(args, " ") {
			case "", "status":
				return store.Report(f.store.Status()), nil
			case "check":
				return f.check()
			case "format confirm":
				if err := f.store.Format(); err != nil {
					return "", err
				}
				return "store area erased and formatted; reboot to mount it", nil
			}
			return usage, nil
		},
	}}
}

// check adds up the boot area, to show that nothing wrote it.
func (f *Flash) check() (string, error) {
	start := time.Now()
	sum, changed, err := f.store.CheckBoot()
	if err != nil {
		return "", err
	}
	note := "the same as at the first check since boot"
	if changed {
		note = "DIFFERENT from the first check since boot: something wrote the boot area"
	}
	return fmt.Sprintf("boot area, first %d KiB: word sum %#08x, %s (%s)",
		f.cfg.Firmware>>10, sum, note, time.Since(start).Round(time.Millisecond)), nil
}
