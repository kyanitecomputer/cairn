// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2600

import (
	"src.kyanite.computer/aspeed-go/hal/spi"
	"src.kyanite.computer/aspeed-go/hal/spinor"
	"src.kyanite.computer/aspeed-go/reg"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/platform/internal/bootflash"
	"src.kyanite.computer/cairn/platform/internal/flashmap"
)

// Addresses of the firmware SPI controller and of the flash behind it.
const (
	fmcBase   = 0x1e620000
	fmcWindow = 0x20000000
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
	ctl := &spi.Controller{Base: fmcBase, WindowBase: fmcWindow, MaxCS: 1, SoC: spi.AST2600}
	if err := ctl.Init(); err != nil {
		return nil, err
	}
	return ctl.Device(0)
}
