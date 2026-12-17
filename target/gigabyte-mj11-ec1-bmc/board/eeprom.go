// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package board

import (
	"io"

	"src.kyanite.computer/aspeed-go/hal/i2c"
	"src.kyanite.computer/aspeed-go/hal/i2c/at24"
)

// The identity EEPROM sits on hardware I2C8 (Linux i2c-7) at 7-bit address
// 0x51. The part is unconfirmed, a 24C256 is suspected, so the reader spans
// everything 16-bit addressing reaches and the size is probed on demand;
// an address past the real size wraps.
const (
	eepromBus  = 8
	eepromAddr = 0x51
)

// EEPROM opens the identity EEPROM for reading. The reader has no write path:
// its only bus traffic is the two address bytes that select where a read
// starts, never a data byte. A failing bus costs a few timeouts, not the boot.
func EEPROM() (io.ReaderAt, error) {
	var scu i2c.SCU
	scu.ReleaseReset()
	if err := scu.EnablePins(eepromBus); err != nil {
		return nil, err
	}
	cfg := i2c.DefaultConfig()
	cfg.Bus = eepromBus
	cfg.APBClockHz = scu.APBClockHz()
	bus, err := i2c.New(cfg)
	if err != nil {
		return nil, err
	}
	ecfg := at24.DefaultConfig()
	ecfg.Bus = bus
	ecfg.Addr = eepromAddr
	ecfg.Size = at24.MaxSize
	return at24.New(ecfg)
}
