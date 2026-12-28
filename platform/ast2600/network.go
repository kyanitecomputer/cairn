// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2600

import (
	soc "github.com/usbarmory/tamago/soc/aspeed/ast2600"

	"src.kyanite.computer/aspeed-go/hal/ast2600net"
	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/aspeed-go/hal/mdio"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/platform/internal/net"
)

// Network returns the network of a board with a PHY on MAC3, in RGMII mode, and
// on MDIO controller 3. The loader has set the clocks, the delays and the pins.
func (s *SoC) Network() cairn.Network {
	return net.Network{
		Hardware: net.Hardware{
			Dedicated: net.Port{
				Name: "MAC3", Base: ftgmac100.AST2600MAC3,
				Enable: func() error { return ast2600net.EnableMAC(3) },
			},
			MDIO:    &mdio.Bus{Base: mdio.AST2600MDIO3},
			Variant: ftgmac100.VariantAST2500,
			DMA:     ftgmac100.DMAOps{Clean: barrier, Invalidate: barrier},
		},
		DMA: s.cfg.DMA,
	}
}

// barrier keeps the accesses to the memory of the MAC in order. The CPU does not
// cache it, but may reorder them with those to the registers.
func barrier(_, _ uintptr) { soc.ARM.DataSyncBarrier() }
