// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package main

import (
	"log/slog"
	"runtime"
	"sync/atomic"
	"time"

	board "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/board"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/crash"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/flashmap"
	mjstore "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/store"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/watchdog"

	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/operator"
	"src.kyanite.computer/core/telemetry/keys"
)

// irqUp is set once the interrupt service runs. Until then the CPU cannot wake
// from a sleep, as the timer that ends it is serviced by that goroutine.
var irqUp atomic.Bool

// flashWait waits for the flash chip: it sleeps once interrupts are serviced,
// and spins before, which is the case while the store is opened in main.
func flashWait(d time.Duration) {
	if irqUp.Load() {
		time.Sleep(d)
		return
	}
	for end := time.Now().Add(d); time.Now().Before(end); {
		runtime.Gosched()
	}
}

// openStore mounts the configuration store on the top of the boot flash, which
// formats the area if it is blank. A format keeps the watchdog from running out
// by restarting it between the erases. It returns the store, and the
// configuration store to use: the flash one, or a RAM one if the flash did not
// come up, which the log says.
func openStore(wd *watchdog.Timer) (*mjstore.Store, *cfgstore.Store) {
	attrs := slog.String(keys.Component, "store")
	for _, line := range flashmap.Describe(flashmap.Areas()) {
		slog.Info("flash map: "+line, attrs)
	}
	ram := func() *cfgstore.Store {
		kv, err := cfgstore.OpenRAMPage(2*1024*1024, cfgstore.MaxRAMPageSize)
		if err != nil {
			slog.Error("cfg: RAM store unavailable", "err", err)
		}
		return kv
	}

	bus, err := board.BootFlash()
	if err != nil {
		slog.Error("store: boot flash unavailable, the configuration is volatile", attrs, "err", err)
		return nil, ram()
	}
	cfg := mjstore.DefaultConfig()
	cfg.Bus = bus
	// Only before the services run: later a kick for each write would keep a
	// BMC alive whose supervisor stands still.
	cfg.Tick = func() {
		if !irqUp.Load() {
			wd.Kick()
		}
	}
	cfg.Sleep = flashWait
	cfg.Checksum = bus.Checksum
	s, err := mjstore.Attach(cfg)
	if err != nil {
		slog.Error("store: not started, the configuration is volatile", attrs, "err", err)
		return nil, ram()
	}
	crash.Quiesce(s.Quiesce)
	st := s.Status()
	slog.Info("store: boot flash identified", attrs,
		"chip", st.Chip.Name, "status_register", st.StatusRegister, "block_protected", st.Protected)
	if err := s.Mount(); err != nil {
		slog.Error("store: not mounted, the configuration is volatile", attrs, "err", err)
		return s, ram()
	}
	st = s.Status()
	slog.Info("store: configuration volume ready", attrs,
		"formatted", st.Formatted, "took", st.MountTook.Round(time.Millisecond), "records", st.Volume.JournalUsedUnits, "compactions", st.Volume.Compactions)
	return s, s.KV()
}

// storeServices returns the services of the flash store, none if the boot flash
// did not come up.
func storeServices(s *mjstore.Store) []operator.Service {
	if s == nil {
		return nil
	}
	return []operator.Service{operator.Permanent(s.Service(mjstore.ServiceConfig{}))}
}
