// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package fru decodes IPMI Platform Management FRU Information Storage
// Definition v1.0 images, as found in the EEPROMs of boards, chassis and
// power supplies.
//
// The decoder is read-only and board-agnostic. It works on a byte slice and
// treats it as untrusted: every offset and length is checked before use,
// checksum failures are reported next to the decoded content rather than
// hiding it, and nothing is allocated in proportion to a length field.
package fru

import (
	"errors"
	"fmt"
)

// Layout constants of the specification.
const (
	// Version is the common header and info area format version.
	Version = 1
	// HeaderSize is the size of the common header.
	HeaderSize = 8
	// Unit is the granule of area offsets and lengths.
	Unit = 8

	// endMark is the type/length byte that ends the fields of an info area.
	endMark = 0xc1
)

// Errors returned by the decoders.
var (
	// ErrShort reports data that ends before the structure does.
	ErrShort = errors.New("fru: data too short")
	// ErrVersion reports a format version other than 1.
	ErrVersion = errors.New("fru: unsupported format version")
	// ErrChecksum reports a header whose bytes do not sum to zero.
	ErrChecksum = errors.New("fru: bad header checksum")
	// ErrRange reports an area offset or length outside the image.
	ErrRange = errors.New("fru: area outside the image")
	// ErrField reports malformed type/length fields in an info area.
	ErrField = errors.New("fru: malformed field")
)

// AreaKind names the areas of a FRU image.
type AreaKind uint8

// Areas, in the order of the common header offsets.
const (
	InternalUse AreaKind = iota
	Chassis
	Board
	Product
	MultiRecord
	numAreas
)

// String returns the area name.
func (k AreaKind) String() string {
	switch k {
	case InternalUse:
		return "internal use"
	case Chassis:
		return "chassis"
	case Board:
		return "board"
	case Product:
		return "product"
	case MultiRecord:
		return "multirecord"
	}
	return fmt.Sprintf("area(%d)", uint8(k))
}

// Header is the decoded common header.
type Header struct {
	// Offsets holds the byte offset of each area, indexed by [AreaKind]; zero
	// means the area is absent.
	Offsets [numAreas]int
}

// checksum returns the sum of b modulo 256. Every checksummed structure of
// the format sums to zero.
func checksum(b []byte) uint8 {
	var s uint8
	for _, v := range b {
		s += v
	}
	return s
}

// ParseHeader decodes the common header at the start of b.
func ParseHeader(b []byte) (Header, error) {
	if len(b) < HeaderSize {
		return Header{}, ErrShort
	}
	if b[0] != Version {
		return Header{}, ErrVersion
	}
	if checksum(b[:HeaderSize]) != 0 {
		return Header{}, ErrChecksum
	}
	var h Header
	for k := range h.Offsets {
		h.Offsets[k] = int(b[1+k]) * Unit
	}
	return h, nil
}

// AreaResult is what [Parse] made of one area the header announces.
type AreaResult struct {
	Kind AreaKind
	// Offset is the byte offset of the area in the image.
	Offset int
	// Size is the area length in bytes: its own length for info areas, the
	// distance to the next area or the end of the image for the others.
	Size int
	// Err is why the area could not be decoded, nil when it was.
	Err error
	// Info is the decoded chassis, board or product area.
	Info *InfoArea
	// Records are the multirecord area's records, up to the first bad one.
	Records []Record
}

// Image is a decoded FRU image.
type Image struct {
	Header Header
	// Areas lists the areas the header announces, in offset order.
	Areas []AreaResult
}

// Parse decodes the FRU image at the start of b. Only an unusable common
// header is an error; problems in an area are in its [AreaResult].
func Parse(b []byte) (*Image, error) {
	h, err := ParseHeader(b)
	if err != nil {
		return nil, err
	}
	img := &Image{Header: h}
	for k := range h.Offsets {
		if h.Offsets[k] != 0 {
			img.Areas = append(img.Areas, AreaResult{Kind: AreaKind(k), Offset: h.Offsets[k]})
		}
	}
	sortByOffset(img.Areas)
	for i := range img.Areas {
		a := &img.Areas[i]
		end := len(b)
		if i+1 < len(img.Areas) {
			end = min(end, img.Areas[i+1].Offset)
		}
		parseArea(a, b, end)
	}
	return img, nil
}

func sortByOffset(a []AreaResult) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j].Offset < a[j-1].Offset; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// parseArea decodes the area a within b; end is the offset the next area, or
// the image, starts at.
func parseArea(a *AreaResult, b []byte, end int) {
	if a.Offset < HeaderSize || a.Offset >= len(b) || a.Offset >= end {
		a.Err = fmt.Errorf("%w: offset %#x", ErrRange, a.Offset)
		return
	}
	area := b[a.Offset:end]
	a.Size = len(area)
	switch a.Kind {
	case InternalUse:
		if area[0] != Version {
			a.Err = ErrVersion
		}
	case MultiRecord:
		a.Records, a.Err = ParseRecords(area)
	default:
		a.Info, a.Err = ParseInfoArea(area, a.Kind)
		if a.Info != nil {
			a.Size = a.Info.Size
		}
	}
}
