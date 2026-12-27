// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2500

import (
	"log/slog"
	stdnet "net"

	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/platform/internal/net"
	"src.kyanite.computer/core/telemetry/keys"
)

// NetworkConfig says what is connected to the MACs.
type NetworkConfig struct {
	// NCSI says that MAC1 is on the sideband of the host's NIC. The board can
	// then share the port of the host.
	NCSI bool
}

// Ports returns the names of the settings for the port to use. The first is the
// dedicated one, the others need NC-SI.
func Ports() []string { return net.ModeNames() }

type network struct {
	soc *SoC
	cfg NetworkConfig
}

var _ interface {
	cairn.Link
	cairn.Services
	cairn.Commands
	cairn.Sections
} = (*net.Net)(nil)

// Network returns the network of a board with a RTL8211E on MAC2, in RGMII mode.
func (s *SoC) Network(cfg NetworkConfig) cairn.Network { return network{s, cfg} }

// Start implements [cairn.Network].
func (n network) Start(c cairn.NetworkConfig) (cairn.Link, error) {
	mode, err := net.ParseMode(c.Interface)
	if err != nil {
		slog.Warn("net: using the dedicated port", slog.String(keys.Component, "net"), "err", err)
	}
	shared := net.SharedMAC(c.MAC, c.SharedMAC)

	cfg := net.DefaultConfig()
	cfg.Mode = mode
	cfg.MAC = mode.StackMAC(c.MAC, shared)
	cfg.DedicatedMAC = c.MAC
	cfg.Sideband = n.cfg.NCSI
	cfg.SidebandMAC = shared
	cfg.Hostname = c.Hostname
	cfg.Static = c.Static
	cfg.DMA = n.soc.cfg.DMA
	link, err := net.Start(cfg)
	if err != nil {
		return nil, err
	}
	slog.Info("net: management interface", slog.String(keys.Component, "net"),
		"mode", mode, "mac", stdnet.HardwareAddr(cfg.MAC[:]), "shared_mac", stdnet.HardwareAddr(shared[:]))
	return link, nil
}
