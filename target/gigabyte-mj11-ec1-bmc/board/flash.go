// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package board

import (
	"src.kyanite.computer/aspeed-go/hal/spi"
)

// BootFlash opens CE0 of the firmware SPI controller, the chip fstart boots
// from. Only the FMC is reachable this way: the SPI controllers of the host's
// flash are other blocks, and the driver refuses their addresses.
//
// Opening it changes nothing in the controller. Every command switches CE0 to
// user mode for its length and puts the read mode of the loader back.
func BootFlash() (*spi.FMCDevice, error) {
	fmc, err := spi.NewFMC(spi.DefaultFMCConfig())
	if err != nil {
		return nil, err
	}
	return fmc.Device(0)
}
