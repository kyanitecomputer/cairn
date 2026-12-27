// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

// Cairn for the BMC of the OCP Leopard server.
package main

import (
	board "github.com/usbarmory/tamago/board/ocp/leopardbmc"

	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/platform/ast2400"
)

func main() {
	soc := ast2400.New(ast2400.Config{DMA: board.DMA(), Retained: board.Retained(), ConsoleTee: board.SetConsoleTee})
	cairn.Main(cairn.Config{
		Board: cairn.Board{ID: "ocp-leopard-bmc", Manufacturer: "OCP", Model: "Leopard"},
		Defaults: config.Defaults{
			Hostname: "leopard-bmc",
			// The chip has no serial number, and where the board keeps its
			// address is not known, so all of them start with this one.
			MgmtMAC:        [6]byte{0x02, 0x4b, 0x59, 0x24, 0x00, 0x01},
			MgmtInterface:  "shared",
			MgmtInterfaces: ast2400.Ports(),
		},
		Platform: soc,
		Store:    soc.Flash(ast2400.FlashMap{Chip: 32 << 20, Firmware: 16 << 20, Store: 2 << 20}),
		Network:  soc.Network(),
	})
}
