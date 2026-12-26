// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

// Cairn for the ASPEED AST2700 DC-SCM evaluation board.
package main

import (
	// The start code and the memory layout of the board.
	_ "github.com/usbarmory/tamago/board/aspeed/ast2700dcscm"

	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/platform/ast2700"
)

func main() {
	soc := ast2700.New(ast2700.Config{})
	cairn.Main(cairn.Config{
		Board: cairn.Board{ID: "ast2700-dcscm-evb", Manufacturer: "ASPEED", Model: "AST2700 DC-SCM EVB"},
		Defaults: config.Defaults{
			Hostname: "ast2700-dcscm",
			// The board has no address of its own that is known, so all of them
			// start with this one.
			MgmtMAC: [6]byte{0x02, 0x4b, 0x59, 0x27, 0x00, 0x01},
		},
		Platform: soc,
		// The 4 MiB above it held message streams in earlier images.
		Store:    soc.Flash(ast2700.FlashConfig{Size: 64 << 20, Offset: 58 << 20, Store: 2 << 20}),
		Network:  soc.Network(),
		WeakKeys: true,
	})
}
