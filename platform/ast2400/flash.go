// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2400

import (
	"src.kyanite.computer/aspeed-go/hal/spi"
	"src.kyanite.computer/aspeed-go/hal/spinor"
	"src.kyanite.computer/aspeed-go/reg"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/platform/internal/bootflash"
	"src.kyanite.computer/cairn/platform/internal/flashmap"
)

// FlashMap says how the boot flash is divided.
type FlashMap = flashmap.Map

// window is byte access to the flash window.
type window struct{}

func (window) Read8(addr uint32) uint8 { return reg.Read8(uintptr(addr)) }

func (window) Write8(addr uint32, b uint8) { reg.Write8(uintptr(addr), b) }

// Flash returns the store on a boot flash that is divided as m says.
func (s *SoC) Flash(m FlashMap) cairn.Store {
	return bootflash.New(bootflash.Config{Map: m, Open: openFlash, Watchdog: s.Dog})
}

func openFlash() (spinor.Bus, error) {
	cfg := spi.DefaultFMCConfig()
	cfg.NoFilters = true
	fmc, err := spi.NewFMC(cfg)
	if err != nil {
		return nil, err
	}
	return fmc.Device(0)
}
