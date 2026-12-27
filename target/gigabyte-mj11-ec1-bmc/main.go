// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

// Cairn for the BMC of the Gigabyte MJ11-EC1.
package main

import (
	"net/netip"

	board "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"

	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/platform/ast2500"
	"src.kyanite.computer/cairn/platform/ast2500/flashmap"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/eeprom"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sensors"
)

const (
	// The EEPROM is on I2C8, which Linux calls i2c-7.
	eepromBus, eepromAddr = 8, 0x51
	// powerGood is GPIOH0. It is high while the supplies of the host are up.
	powerGood = 56
)

func main() {
	soc := ast2500.New(ast2500.Config{
		DMA: board.DMA(), Retained: board.Retained(), ConsoleTee: board.SetConsoleTee,
		OpenBridges: openBridges,
	})
	cairn.Main(cairn.Config{
		// The enclosure is a rack mount one, but that makes the OCP Baseline
		// profile ask for a health and an indicator LED, which are missing yet.
		Board: cairn.Board{ID: "gigabyte-mj11-ec1-bmc", Manufacturer: "Gigabyte", Model: "MJ11-EC1"},
		Defaults: config.Defaults{
			Hostname:       "mj11-ec1-bmc",
			MgmtIP:         netip.MustParsePrefix("192.168.0.2/24"),
			MgmtInterface:  "dedicated",
			MgmtInterfaces: ast2500.Ports(),
		},
		Platform: soc,
		Store:    soc.Flash(flashmap.Map{Chip: 64 << 20, Firmware: 16 << 20, Store: 2 << 20}),
		Identity: eeprom.New(soc.EEPROM(eepromBus, eepromAddr)),
		Network:  soc.Network(ast2500.NetworkConfig{NCSI: true}),
		Host:     soc.Host("Gigabyte MJ11-EC1", powerGood),
		Control:  sensors.Groups(),
	})
}
