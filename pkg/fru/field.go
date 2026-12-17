// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package fru

import "strings"

// FieldType is the encoding of a type/length field.
type FieldType uint8

// Field encodings (specification section 13).
const (
	// Binary is a raw byte string.
	Binary FieldType = iota
	// BCDPlus is two digits per byte, high nibble first, with space, dash
	// and period.
	BCDPlus
	// ASCII6 is packed 6-bit ASCII, four characters in three bytes.
	ASCII6
	// Text is 8-bit ASCII or Latin-1.
	Text
)

// Field is one type/length field. Data aliases the image it came from.
type Field struct {
	Type FieldType
	Data []byte
}

// Len returns the number of bytes the field holds as stored, which is what
// callers show in place of a value they must not print.
func (f Field) Len() int { return len(f.Data) }

// String decodes the field to printable text. Characters that could do harm
// on a terminal are replaced by '?'. A 6-bit ASCII field whose length is not a
// multiple of three bytes ends in the padding bits, which decode to a space.
func (f Field) String() string {
	var b strings.Builder
	switch f.Type {
	case BCDPlus:
		const digits = "0123456789 -.???"
		for _, v := range f.Data {
			b.WriteByte(digits[v>>4])
			b.WriteByte(digits[v&0xf])
		}
	case ASCII6:
		for i := range len(f.Data) * 8 / 6 {
			bit := i * 6
			v := uint(f.Data[bit/8]) >> (bit % 8)
			if bit%8 > 2 && bit/8+1 < len(f.Data) {
				v |= uint(f.Data[bit/8+1]) << (8 - bit%8)
			}
			b.WriteByte(printable(byte(v&0x3f) + 0x20))
		}
	case Binary:
		const hex = "0123456789abcdef"
		for _, v := range f.Data {
			b.WriteByte(hex[v>>4])
			b.WriteByte(hex[v&0xf])
		}
	default:
		for _, v := range f.Data {
			b.WriteRune(printableRune(v))
		}
	}
	return b.String()
}

func printable(c byte) byte {
	if c < 0x20 || c > 0x7e {
		return '?'
	}
	return c
}

// printableRune maps a Latin-1 byte to itself unless it is a control code.
func printableRune(c byte) rune {
	if c < 0x20 || c == 0x7f || (c >= 0x80 && c < 0xa0) {
		return '?'
	}
	return rune(c)
}

// parseField decodes the type/length field at the start of b. end is true
// for the end-of-fields marker, n is the number of bytes consumed.
func parseField(b []byte) (f Field, n int, end bool, err error) {
	if len(b) == 0 {
		return Field{}, 0, false, ErrField
	}
	if b[0] == endMark {
		return Field{}, 1, true, nil
	}
	l := int(b[0] & 0x3f)
	if 1+l > len(b) {
		return Field{}, 0, false, ErrField
	}
	return Field{Type: FieldType(b[0] >> 6), Data: b[1 : 1+l]}, 1 + l, false, nil
}
