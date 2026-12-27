// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2700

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

// window is byte access to the flash window, which is above what 32 bits reach.
// Its addresses begin at 0.
type window struct{}

func (window) Read8(addr uint32) uint8 { return reg.Read8(spi.AST2700FMCWindow + uintptr(addr)) }

func (window) Write8(addr uint32, b uint8) { reg.Write8(spi.AST2700FMCWindow+uintptr(addr), b) }

// Flash returns the store on a boot flash that is divided as m says, on chip
// select 0 of the FMC.
func (s *SoC) Flash(m FlashMap) cairn.Store {
	return bootflash.New(bootflash.Config{Map: m, Open: openFlash, Watchdog: s.Dog})
}

func openFlash() (spinor.Bus, error) {
	ctl := &spi.Controller{Base: spi.AST2700FMCBase, WindowBase: spi.AST2700FMCWindow, MaxCS: 3, SoC: spi.AST2700}
	if err := ctl.Init(); err != nil {
		return nil, err
	}
	return ctl.Device(0)
}
