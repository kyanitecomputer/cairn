// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package fru

import "strings"

// Identity is what a FRU image says about the unit: who made it, what it is
// and which one it is.
type Identity struct {
	Manufacturer string
	Model        string
	PartNumber   string
	SerialNumber string
	AssetTag     string
}

// source names a standard field of an info area.
type source struct {
	kind  AreaKind
	field string
}

// Identity collects the identity from the product, board and chassis areas.
// Vendors fill them differently, so each value is the first non-empty one in
// the order that names the finished unit before its parts: the product area,
// then the board, then, for part and serial number only, the chassis. Fields
// are trimmed of the blanks that fixed-width fields pad with.
func (img *Image) Identity() Identity {
	areas := map[AreaKind]*InfoArea{}
	for _, a := range img.Areas {
		if a.Info != nil && a.Err == nil {
			areas[a.Kind] = a.Info
		}
	}
	first := func(from ...source) string {
		for _, s := range from {
			a := areas[s.kind]
			if a == nil {
				continue
			}
			if f, ok := a.Named(s.field); ok {
				if v := strings.TrimSpace(f.String()); v != "" {
					return v
				}
			}
		}
		return ""
	}
	return Identity{
		Manufacturer: first(source{Product, "manufacturer"}, source{Board, "manufacturer"}),
		Model:        first(source{Product, "product name"}, source{Board, "product name"}),
		PartNumber:   first(source{Product, "part number"}, source{Board, "part number"}, source{Chassis, "part number"}),
		SerialNumber: first(source{Product, "serial number"}, source{Board, "serial number"}, source{Chassis, "serial number"}),
		AssetTag:     first(source{Product, "asset tag"}),
	}
}
