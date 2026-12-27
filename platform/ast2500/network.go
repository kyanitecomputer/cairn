// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2500

import (
	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/aspeed-go/hal/mdio"
	"src.kyanite.computer/aspeed-go/hal/scu"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/platform/internal/net"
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

// Network returns the network of a board with a PHY on MAC2, in RGMII mode.
func (s *SoC) Network(cfg NetworkConfig) cairn.Network {
	return net.Network{
		Hardware: net.Hardware{
			Dedicated: net.Port{Name: "MAC2", Base: ftgmac100.AST2500MAC2, Enable: enableMAC(2)},
			Shared:    net.Port{Name: "MAC1", Base: ftgmac100.AST2500MAC1, Enable: enableMAC(1)},
			MDIO:      &mdio.MACBus{Base: ftgmac100.AST2500MAC2},
			Variant:   ftgmac100.VariantAST2500,
		},
		NCSI: cfg.NCSI,
		DMA:  s.cfg.DMA,
	}
}

func enableMAC(index int) func() error {
	return func() error { return net.EnableMAC(scu.Unit{}, index) }
}
