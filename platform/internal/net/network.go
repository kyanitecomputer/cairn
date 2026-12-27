// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package net

import (
	"log/slog"
	stdnet "net"

	"src.kyanite.computer/cairn"
	"src.kyanite.computer/core/telemetry/keys"
)

// Network is the network of a board.
type Network struct {
	Hardware Hardware
	// NCSI says that the shared MAC is on the sideband of the host's NIC. The
	// board can then share the port of the host, and has to without a
	// dedicated one.
	NCSI bool
	// DMA is memory for the MACs that the CPU does not cache.
	DMA []byte
}

var _ interface {
	cairn.Link
	cairn.Services
	cairn.Commands
	cairn.Sections
} = (*Net)(nil)

// Start implements [cairn.Network].
func (n Network) Start(c cairn.NetworkConfig) (cairn.Link, error) {
	mode, shared := ModeDedicated, SharedMAC(c.MAC, c.SharedMAC)
	switch {
	case !n.Hardware.hasDedicated():
		mode, shared = ModeShared, c.MAC // the only port, so the only address
	case c.Interface != "":
		m, err := ParseMode(c.Interface)
		if err != nil {
			slog.Warn("net: using the dedicated port", slog.String(keys.Component, "net"), "err", err)
		}
		mode = m
	}

	cfg := DefaultConfig()
	cfg.Hardware = n.Hardware
	cfg.Mode = mode
	cfg.MAC = mode.StackMAC(c.MAC, shared)
	cfg.DedicatedMAC = c.MAC
	cfg.Sideband = n.NCSI
	cfg.SidebandMAC = shared
	cfg.Hostname = c.Hostname
	cfg.Static = c.Static
	cfg.DMA = n.DMA
	link, err := Start(cfg)
	if err != nil {
		return nil, err
	}
	attrs := []any{slog.String(keys.Component, "net"), "mode", mode, "mac", stdnet.HardwareAddr(cfg.MAC[:])}
	if n.NCSI {
		attrs = append(attrs, "shared_mac", stdnet.HardwareAddr(shared[:]))
	}
	slog.Info("net: management interface", attrs...)
	return link, nil
}
