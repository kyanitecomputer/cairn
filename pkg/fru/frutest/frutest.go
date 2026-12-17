// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package frutest builds synthetic IPMI FRU images for tests and emulators.
// It is the encoder the decoder in package fru is tested against, written
// straight from the specification so that the two do not share mistakes.
package frutest

import "src.kyanite.computer/cairn/pkg/fru"

// Text encodes s as an 8-bit ASCII type/length field.
func Text(s string) []byte { return append([]byte{0xc0 | byte(len(s))}, s...) }

// Binary encodes b as a binary type/length field.
func Binary(b []byte) []byte { return append([]byte{byte(len(b))}, b...) }

// BCD encodes digits ("0123456789 -.") as a BCD plus field.
func BCD(s string) []byte {
	code := func(c byte) byte {
		switch {
		case c >= '0' && c <= '9':
			return c - '0'
		case c == ' ':
			return 0xa
		case c == '-':
			return 0xb
		case c == '.':
			return 0xc
		}
		panic("frutest: not a BCD plus character")
	}
	out := []byte{0x40 | byte((len(s)+1)/2)}
	for i := 0; i < len(s); i += 2 {
		hi := code(s[i])
		lo := byte(0xa) // pad an odd count with a space
		if i+1 < len(s) {
			lo = code(s[i+1])
		}
		out = append(out, hi<<4|lo)
	}
	return out
}

// ASCII6 encodes s, characters 0x20 to 0x5f, as a packed 6-bit ASCII field.
func ASCII6(s string) []byte {
	var packed []byte
	var acc, bits uint
	for _, c := range []byte(s) {
		if c < 0x20 || c > 0x5f {
			panic("frutest: not a 6-bit ASCII character")
		}
		acc |= uint(c-0x20) << bits
		bits += 6
		for bits >= 8 {
			packed = append(packed, byte(acc))
			acc >>= 8
			bits -= 8
		}
	}
	if bits > 0 {
		packed = append(packed, byte(acc))
	}
	return append([]byte{0x80 | byte(len(packed))}, packed...)
}

// Empty is a zero-length field, which says "no information".
var Empty = []byte{0xc0}

// Info builds a chassis, board or product area from already encoded fields.
// The fields are the standard ones then the custom ones. mfgMinutes is used
// by board areas, typeOrLang is the chassis type or the language code.
func Info(kind fru.AreaKind, typeOrLang uint8, mfgMinutes uint32, fields ...[]byte) []byte {
	a := []byte{fru.Version, 0, typeOrLang}
	if kind == fru.Board {
		a = append(a, byte(mfgMinutes), byte(mfgMinutes>>8), byte(mfgMinutes>>16))
	}
	for _, f := range fields {
		a = append(a, f...)
	}
	a = append(a, 0xc1)
	for (len(a)+1)%fru.Unit != 0 {
		a = append(a, 0)
	}
	a = append(a, 0)
	a[1] = byte(len(a) / fru.Unit)
	a[len(a)-1] = -sum(a)
	return a
}

// Record builds a multirecord with the given type and data.
func Record(typ uint8, last bool, data []byte) []byte {
	h := []byte{typ, 0x02, byte(len(data)), -sum(data), 0}
	if last {
		h[1] |= 0x80
	}
	h[4] = -sum(h[:4])
	return append(h, data...)
}

// Layout is where Image puts each area, in bytes; zero leaves it out.
type Layout struct {
	Internal, Chassis, Board, Product, Multi int
}

// Image builds a FRU image of size bytes with the given areas at the layout's
// offsets. A nil area is left out. Bytes not used by an area are 0xff.
func Image(size int, l Layout, internal, chassis, board, product, multi []byte) []byte {
	img := make([]byte, size)
	for i := range img {
		img[i] = 0xff
	}
	hdr := make([]byte, fru.HeaderSize)
	hdr[0] = fru.Version
	for i, a := range []struct {
		off  int
		data []byte
	}{{l.Internal, internal}, {l.Chassis, chassis}, {l.Board, board}, {l.Product, product}, {l.Multi, multi}} {
		if a.data == nil {
			continue
		}
		hdr[1+i] = byte(a.off / fru.Unit)
		copy(img[a.off:], a.data)
	}
	hdr[7] = -sum(hdr[:7])
	copy(img, hdr)
	return img
}

func sum(b []byte) byte {
	var s byte
	for _, v := range b {
		s += v
	}
	return s
}
