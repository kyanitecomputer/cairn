// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package bootflash is the store of a board on its boot flash, with the services
// and commands for it.
package bootflash

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"src.kyanite.computer/aspeed-go/hal/spinor"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/platform/internal/flashmap"
	"src.kyanite.computer/cairn/platform/internal/store"
	"src.kyanite.computer/cairn/platform/internal/watchdog"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/operator"
	"src.kyanite.computer/core/telemetry/keys"
)

// Config says what the store is on.
type Config struct {
	// Map says how the flash is divided.
	Map flashmap.Map
	// Open returns chip select 0 of the controller of the boot flash. One that
	// can add up the flash has the method Checksum of [spi.FMCDevice].
	Open func() (spinor.Bus, error)
	// Watchdog returns the armed watchdog.
	Watchdog func() *watchdog.Timer
	// Sleep is how to wait for the flash, [time.Sleep] if nil.
	Sleep func(time.Duration)
}

// Flash is the store on the boot flash. The flash of the host is on other
// controllers, which it cannot reach.
type Flash struct {
	cfg   Config
	store *store.Store // nil if the flash did not come up
	sums  bool         // the controller can add up the flash
}

var _ interface {
	cairn.Store
	cairn.Services
	cairn.Commands
} = (*Flash)(nil)

// New returns the store. It touches no hardware.
func New(cfg Config) *Flash { return &Flash{cfg: cfg} }

// Open implements [cairn.Store]. It formats the area if it is blank.
func (f *Flash) Open() (*cfgstore.Store, error) {
	attrs := slog.String(keys.Component, "store")
	for _, line := range flashmap.Describe(f.cfg.Map.Areas()) {
		slog.Info("flash map: "+line, attrs)
	}
	bus, err := f.cfg.Open()
	if err != nil {
		return nil, err
	}
	dog := f.cfg.Watchdog()
	cfg := store.DefaultConfig(f.cfg.Map)
	cfg.Bus = bus
	cfg.Tick = dog.BootKick
	cfg.WatchdogLeft = dog.Remaining
	cfg.Sleep = f.cfg.Sleep
	if c, ok := bus.(interface {
		Checksum(off int64, n int) (uint32, error)
	}); ok {
		cfg.Checksum, f.sums = c.Checksum, true
	}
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

// Services implements [cairn.Services]: the check of the boot area, if the
// controller can do it.
func (f *Flash) Services() []operator.Service {
	if f.store == nil || !f.sums {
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
		f.cfg.Map.Firmware>>10, sum, note, time.Since(start).Round(time.Millisecond)), nil
}
