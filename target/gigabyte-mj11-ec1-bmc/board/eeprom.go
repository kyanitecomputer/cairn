// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package board

import (
	"io"

	"src.kyanite.computer/aspeed-go/hal/i2c"
	"src.kyanite.computer/aspeed-go/hal/i2c/at24"
)

// The SKU EEPROM sits on hardware I2C8 (Linux i2c-7) at 7-bit address 0x51.
// Its first 16 KiB hold the SKU image; the board FRU starts at 0x4000. The
// part itself is unconfirmed, a 24C256 is suspected, so only the area every
// 16-bit addressed 24Cxx covers is exposed.
const (
	skuBus  = 8
	skuAddr = 0x51
	skuSize = 0x4000
)

// SKUEEPROM opens the SKU EEPROM for reading. The reader has no write path,
// and a failing bus costs a few timeouts, not the boot.
func SKUEEPROM() (io.ReaderAt, error) {
	var scu i2c.SCU
	scu.ReleaseReset()
	if err := scu.EnablePins(skuBus); err != nil {
		return nil, err
	}
	cfg := i2c.DefaultConfig()
	cfg.Bus = skuBus
	cfg.APBClockHz = scu.APBClockHz()
	bus, err := i2c.New(cfg)
	if err != nil {
		return nil, err
	}
	ecfg := at24.DefaultConfig()
	ecfg.Bus = bus
	ecfg.Addr = skuAddr
	ecfg.Size = skuSize
	return at24.New(ecfg)
}
