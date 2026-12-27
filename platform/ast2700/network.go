// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2700

import (
	soc "github.com/usbarmory/tamago/soc/aspeed/ast2700"

	"src.kyanite.computer/aspeed-go/hal/ast2700net"
	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/aspeed-go/hal/mdio"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/platform/internal/net"
)

// Network returns the network of a board with a PHY on MAC0, in RGMII mode.
func (s *SoC) Network() cairn.Network {
	return net.Network{
		Hardware: net.Hardware{
			Dedicated: net.Port{Name: "MAC0", Base: ftgmac100.AST2700MAC0, Enable: enableMAC0},
			MDIO:      &mdio.Bus{Base: mdio.AST2700MDIO0},
			Variant:   ftgmac100.VariantAST2700,
			DMA:       ftgmac100.DMAOps{Clean: barrier, Invalidate: barrier},
		},
		DMA: s.cfg.DMA,
	}
}

// enableMAC0 enables the MAC. The BootMCU has set its clocks.
func enableMAC0() error {
	ast2700net.EnableMAC0RGMII()
	return nil
}

// barrier keeps the accesses to the memory of the MAC in order. The CPU does not
// cache it, but may reorder them. Cleaning a cache line ends in a DSB.
func barrier(addr, _ uintptr) { soc.ARM.CleanDataCache(uint(addr), 1) }
