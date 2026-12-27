// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build linux

package main

import (
	"context"
	"io"
	"log/slog"
	"net/netip"

	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/bmccmd"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/core/watchdog"
)

// platform is the host in the place of the chip.
type platform Sim

var _ interface {
	cairn.Platform
	cairn.Restarter
} = (*platform)(nil)

func (*platform) Name() string { return "host simulation" }

func (p *platform) Console() io.ReadWriter {
	return struct {
		io.Reader
		io.Writer
	}{p.cfg.In, p.cfg.Out}
}

func (*platform) Entropy() error           { return nil }
func (*platform) Watchdog() watchdog.Timer { return nil }
func (*platform) MemoryLimit() int64       { return 0 }

func (p *platform) Fail(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
}

// Restart ends the simulator: there is no board to restart, and the store in
// RAM would not survive it.
func (p *platform) Restart() {
	slog.Info("restart: the simulator exits", slog.String(keys.Component, "sim"))
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		p.cancel()
	}
}

// identity is what an EEPROM would tell.
type identity struct{}

func (identity) Read() (cairn.Facts, error) {
	id := redfishtest.New().Config().Identity
	return cairn.Facts{
		PartNumber: id.PartNumber, SerialNumber: id.SerialNumber, AssetTag: id.AssetTag,
		Unique: "02:00:00:12:34:56",
	}, nil
}

// network has the ports of the fake board. The sockets are those of the host.
type network struct{ ports []redfishbmc.Interface }

func (n network) Start(cairn.NetworkConfig) (cairn.Link, error) { return n, nil }

func (n network) Interfaces() []redfishbmc.Interface { return n.ports }

func (n network) WaitReady(context.Context) netip.Addr { return n.ports[0].Address.Addr() }

func (n network) Sections() []bmccmd.Section {
	return []bmccmd.Section{{Name: "net", Help: "management ports", Text: func() string { return netText(n.ports) }}}
}
