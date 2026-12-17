// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package fru

import (
	"fmt"
	"time"
)

// Names of the standard fields of each info area, in storage order.
var (
	chassisFields = []string{"part number", "serial number"}
	boardFields   = []string{"manufacturer", "product name", "serial number", "part number", "FRU file ID"}
	productFields = []string{"manufacturer", "product name", "part number", "version", "serial number", "asset tag", "FRU file ID"}
)

// FieldNames returns the names of the standard fields of an info area kind,
// in the order they are stored. It is nil for the other areas.
func FieldNames(k AreaKind) []string {
	switch k {
	case Chassis:
		return chassisFields
	case Board:
		return boardFields
	case Product:
		return productFields
	}
	return nil
}

// InfoArea is a decoded chassis, board or product information area.
type InfoArea struct {
	Kind AreaKind
	// Size is the area length in bytes as the area declares it.
	Size int
	// ChecksumOK reports whether the area's bytes sum to zero.
	ChecksumOK bool
	// ChassisType is the chassis type code; chassis areas only.
	ChassisType uint8
	// Language is the language code; board and product areas only.
	Language uint8
	// MfgMinutes is the manufacturing time in minutes since 1996-01-01 UTC,
	// zero when unspecified; board areas only.
	MfgMinutes uint32
	// Standard holds the standard fields in [FieldNames] order. An area may
	// end the list early, so it can be shorter than FieldNames.
	Standard []Field
	// Custom holds the custom fields after the standard ones.
	Custom []Field
}

// Named returns the standard field called name, one of [FieldNames].
func (a *InfoArea) Named(name string) (Field, bool) {
	for i, n := range FieldNames(a.Kind) {
		if n == name && i < len(a.Standard) {
			return a.Standard[i], true
		}
	}
	return Field{}, false
}

// Manufactured returns the manufacturing time, false when unspecified.
func (a *InfoArea) Manufactured() (time.Time, bool) {
	if a.MfgMinutes == 0 {
		return time.Time{}, false
	}
	epoch := time.Date(1996, 1, 1, 0, 0, 0, 0, time.UTC)
	return epoch.Add(time.Duration(a.MfgMinutes) * time.Minute), true
}

// ParseInfoArea decodes the chassis, board or product area of kind that starts
// at the beginning of b. A bad checksum does not stop the decoding; it is
// reported in the result.
func ParseInfoArea(b []byte, kind AreaKind) (*InfoArea, error) {
	names := FieldNames(kind)
	if names == nil {
		return nil, fmt.Errorf("fru: %v is not an info area", kind)
	}
	if len(b) < 2 {
		return nil, ErrShort
	}
	if b[0] != Version {
		return nil, ErrVersion
	}
	size := int(b[1]) * Unit
	if size == 0 || size > len(b) {
		return nil, fmt.Errorf("%w: length %d, %d bytes available", ErrRange, size, len(b))
	}
	area := b[:size]
	a := &InfoArea{Kind: kind, Size: size, ChecksumOK: checksum(area) == 0}

	// An area is at least one unit long, so the fixed fields below always
	// fit before the checksum byte that the field list must not run into.
	pos, body := 2, area[:size-1]
	if kind == Chassis {
		a.ChassisType = body[pos]
		pos++
	} else {
		a.Language = body[pos]
		pos++
		if kind == Board {
			a.MfgMinutes = uint32(body[pos]) | uint32(body[pos+1])<<8 | uint32(body[pos+2])<<16
			pos += 3
		}
	}
	for {
		f, n, end, err := parseField(body[pos:])
		if err != nil {
			return a, fmt.Errorf("%w at offset %d", err, pos)
		}
		pos += n
		if end {
			return a, nil
		}
		if len(a.Standard) < len(names) {
			a.Standard = append(a.Standard, f)
		} else {
			a.Custom = append(a.Custom, f)
		}
	}
}
