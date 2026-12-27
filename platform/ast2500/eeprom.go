// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2500

import (
	"io"
	"sync"

	"src.kyanite.computer/aspeed-go/hal/i2c"
	"src.kyanite.computer/aspeed-go/hal/i2c/at24"
)

// EEPROM returns the EEPROM at a 7-bit address of an I2C bus, counted from 1 as
// in the datasheet. It has to take 16-bit addresses. The size is not checked: an
// address past it wraps.
//
// It can only be read. The bus is opened at the first read.
func (*SoC) EEPROM(bus int, addr uint16) io.ReaderAt {
	return &eeprom{open: sync.OnceValues(func() (io.ReaderAt, error) {
		var scu i2c.SCU
		scu.ReleaseReset()
		if err := scu.EnablePins(bus); err != nil {
			return nil, err
		}
		cfg := i2c.DefaultConfig()
		cfg.Bus = bus
		cfg.APBClockHz = scu.APBClockHz()
		b, err := i2c.New(cfg)
		if err != nil {
			return nil, err
		}
		ecfg := at24.DefaultConfig()
		ecfg.Bus, ecfg.Addr, ecfg.Size = b, addr, at24.MaxSize
		return at24.New(ecfg)
	})}
}

type eeprom struct {
	open func() (io.ReaderAt, error)
}

func (e *eeprom) ReadAt(b []byte, off int64) (int, error) {
	r, err := e.open()
	if err != nil {
		return 0, err
	}
	return r.ReadAt(b, off)
}
