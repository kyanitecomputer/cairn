// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

// Package dcache maintains the CA35 data cache around DMA by address range.
package dcache

import "github.com/usbarmory/tamago/soc/aspeed/ast2700"

// Clean writes the cache lines covering [addr, addr+size) back to memory
// before a device reads them.
func Clean(addr, size uintptr) {
	ast2700.ARM.CleanDataCache(uint(addr), int(size))
}

// Invalidate cleans and then invalidates the cache lines covering
// [addr, addr+size) before the CPU reads what a device wrote. Cleaning
// first keeps dirty data that shares a line with the buffer, as DC CIVAC
// did; the buffer itself must not be written by the CPU while the device
// owns it.
func Invalidate(addr, size uintptr) {
	ast2700.ARM.CleanDataCache(uint(addr), int(size))
	ast2700.ARM.InvalidateDataCache(uint(addr), int(size))
}
