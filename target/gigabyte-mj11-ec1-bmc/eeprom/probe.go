// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package eeprom reports the layout of the MJ11-EC1 identity EEPROM: its size,
// the SKU image at its start and the IPMI FRU areas behind it. It is a
// diagnostic for finding out what a unit really holds, so it only reads, and
// it never returns the serial numbers, asset tags or custom fields it meets.
package eeprom

import (
	"bytes"
	"fmt"
	"io"
)

// MaxSize is the largest EEPROM 16-bit addressing reaches.
const MaxSize = 1 << 16

// Size probing: a 24Cxx ignores the address bits above its capacity, so when
// the bytes at offset S equal those at offset 0, the chip is S bytes. The
// probe compares two windows below the smallest candidate, which a
// 16-bit-addressed part can have (24C32, 4 KiB).
const (
	probeWindow = 64
	probeSecond = 0x800
	minSize     = 0x1000
)

// SizeKind says how much a size probe found out.
type SizeKind int

// Probe outcomes.
const (
	// SizeUnknown means the probe could not tell, see SizeResult.Reason.
	SizeUnknown SizeKind = iota
	// SizeExact means the address wraps at Bytes.
	SizeExact
	// SizeAtLeast means no wrap was seen below 64 KiB, so the part is at
	// least Bytes, the most 16-bit addressing reaches.
	SizeAtLeast
)

// SizeResult is the outcome of [Probe].
type SizeResult struct {
	Kind  SizeKind
	Bytes int
	// Reason says why the size is unknown.
	Reason string
}

// Probe finds the EEPROM size by address wrap, with reads only.
func Probe(r io.ReaderAt) SizeResult {
	first, second := make([]byte, probeWindow), make([]byte, probeWindow)
	if err := readFull(r, first, 0); err != nil {
		return SizeResult{Reason: err.Error()}
	}
	if err := readFull(r, second, probeSecond); err != nil {
		return SizeResult{Reason: err.Error()}
	}
	if uniform(first) {
		return SizeResult{Reason: "the start of the EEPROM is blank, so a wrap cannot be told from erased cells"}
	}
	buf := make([]byte, probeWindow)
	for size := minSize; size < MaxSize; size <<= 1 {
		if err := readFull(r, buf, int64(size)); err != nil {
			return SizeResult{Reason: err.Error()}
		}
		if !bytes.Equal(buf, first) {
			continue
		}
		if err := readFull(r, buf, int64(size+probeSecond)); err != nil {
			return SizeResult{Reason: err.Error()}
		}
		if bytes.Equal(buf, second) {
			return SizeResult{Kind: SizeExact, Bytes: size}
		}
	}
	return SizeResult{Kind: SizeAtLeast, Bytes: MaxSize}
}

func readFull(r io.ReaderAt, b []byte, off int64) error {
	n, err := r.ReadAt(b, off)
	if n == len(b) {
		return nil
	}
	if err == nil {
		err = io.ErrUnexpectedEOF
	}
	return fmt.Errorf("read at %#x: %w", off, err)
}

func uniform(b []byte) bool {
	for _, v := range b[1:] {
		if v != b[0] {
			return false
		}
	}
	return true
}
