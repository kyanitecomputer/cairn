// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2400

import (
	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/aspeed-go/hal/scu"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/platform/internal/net"
)

// Ports returns the names of the settings for the port to use.
func Ports() []string { return []string{net.ModeShared.String()} }

// Network returns the network of a board that has no port of its own, but MAC1 on
// the NC-SI sideband of the host's NIC. The MACs are those of the AST2500.
func (s *SoC) Network() cairn.Network {
	return net.Network{
		Hardware: net.Hardware{
			Shared: net.Port{
				Name: "MAC1", Base: ftgmac100.AST2500MAC1,
				Enable: func() error { return net.EnableMAC(scu.Unit{}, 1) },
			},
			Variant: ftgmac100.VariantAST2500,
		},
		NCSI: true,
		DMA:  s.cfg.DMA,
	}
}
