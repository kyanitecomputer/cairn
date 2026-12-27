// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

// Cairn for the ASPEED AST2700 DC-SCM evaluation board.
package main

import (
	board "github.com/usbarmory/tamago/board/aspeed/ast2700dcscm"

	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/platform/ast2700"
)

func main() {
	soc := ast2700.New(ast2700.Config{
		DMA: board.DMA(), Retained: board.Retained(), ConsoleTee: board.SetConsoleTee,
	})
	cairn.Main(cairn.Config{
		Board: cairn.Board{ID: "ast2700-dcscm-evb", Manufacturer: "ASPEED", Model: "AST2700 DC-SCM EVB"},
		Defaults: config.Defaults{
			Hostname: "ast2700-dcscm",
			// The board has no address of its own that is known, so all of them
			// start with this one.
			MgmtMAC: [6]byte{0x02, 0x4b, 0x59, 0x27, 0x00, 0x01},
		},
		Platform: soc,
		// The store has its place and its erase unit from earlier images,
		// which kept message streams in the 4 MiB above it.
		Store: soc.Flash(ast2700.FlashMap{
			Chip: 64 << 20, Firmware: 58 << 20, Offset: 58 << 20, Store: 2 << 20, Erase: 4 << 10,
		}),
		Network:  soc.Network(),
		WeakKeys: true,
	})
}
