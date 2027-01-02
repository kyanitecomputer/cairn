// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

// Cairn for the BMC of the Gigabyte MJ11-EC1.
package main

import (
	"net/netip"

	board "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"

	"src.kyanite.computer/aspeed-go/hal/gpio"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/platform/ast2500"
	"src.kyanite.computer/cairn/platform/ast2500/hostlines"
	"src.kyanite.computer/cairn/platform/ast2500/indicators"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/eeprom"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sensors"
	"src.kyanite.computer/redfish/gen"
)

const (
	// The EEPROM is on I2C8, which Linux calls i2c-7.
	eepromBus, eepromAddr = 8, 0x51
)

// hostWiring is found out on the board. The buttons of the front panel are on D0,
// D2 and D4, and the host is on the pins after them.
func hostWiring() hostlines.Config {
	return hostlines.Config{
		PowerGood: 56, // H0
		Ready:     3,  // A3
		Buttons: map[bmcdev.Button]gpio.Pin{
			bmcdev.PowerButton: 24, bmcdev.ResetButton: 26, bmcdev.NMIButton: 28,
		},
	}
}

func main() {
	soc := ast2500.New(ast2500.Config{
		DMA: board.DMA(), Retained: board.Retained(), ConsoleTee: board.SetConsoleTee,
		OpenBridges: openBridges, Channels: sensors.Channels(), DriveFans: driveFans,
	})
	cairn.Main(cairn.Config{
		Board: cairn.Board{ID: "gigabyte-mj11-ec1-bmc", Manufacturer: "Gigabyte", Model: "MJ11-EC1", Chassis: gen.ChassisTypeRackMount},
		Defaults: config.Defaults{
			Hostname:       "mj11-ec1-bmc",
			MgmtIP:         netip.MustParsePrefix("192.168.0.2/24"),
			MgmtInterface:  "dedicated",
			MgmtInterfaces: ast2500.Ports(),
			PanelButtons:   true,
		},
		Platform: soc,
		Store:    soc.Flash(ast2500.FlashMap{Chip: 64 << 20, Firmware: 16 << 20, Store: 2 << 20}),
		Identity: eeprom.New(soc.EEPROM(eepromBus, eepromAddr)),
		Network:  soc.Network(ast2500.NetworkConfig{NCSI: true}),
		Host:     cairn.Host{Lines: soc.Host(hostWiring()), Console: soc.HostConsole()},
		Control:  sensors.Groups(),
		Indicators: soc.Indicators(indicators.Config{
			Heartbeat: 48, Location: 49, Power: 50, Fault: 51, // G0 to G3
			Button: 134, // Q6
		}),
	})
}
