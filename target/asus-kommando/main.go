// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

// Cairn for the Asus Kommando, a BMC on a PCIe card.
package main

import (
	board "github.com/usbarmory/tamago/board/asus/kommando"

	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/platform/ast2600"
)

func main() {
	soc := ast2600.New(ast2600.Config{DMA: board.DMA(), Retained: board.Retained(), ConsoleTee: board.SetConsoleTee})
	cairn.Main(cairn.Config{
		Board: cairn.Board{ID: "asus-kommando", Manufacturer: "ASUS", Model: "Kommando"},
		Defaults: config.Defaults{
			Hostname: "kommando",
			// Where the card keeps its address is not known, so all of them
			// start with this one.
			MgmtMAC: [6]byte{0x02, 0x4b, 0x59, 0x26, 0x00, 0x01},
		},
		Platform: soc,
		Store:    soc.Flash(ast2600.FlashMap{Chip: 64 << 20, Firmware: 16 << 20, Store: 2 << 20}),
		Network:  soc.Network(),
	})
}
