// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package fru

import "fmt"

// RecordHeaderSize is the size of a multirecord header.
const RecordHeaderSize = 5

// Record is one multirecord area record. Data aliases the image.
type Record struct {
	// Type is the record type ID.
	Type uint8
	// Version is the record format version, 2 in the current specification.
	Version uint8
	// EndOfList marks the last record of the area.
	EndOfList bool
	// DataOK reports whether the record data sums with its checksum to zero.
	DataOK bool
	Data   []byte
}

// TypeName returns the name of a standard record type, or "OEM" for the
// OEM range and "" for reserved ones.
func TypeName(t uint8) string {
	switch t {
	case 0x00:
		return "power supply information"
	case 0x01:
		return "DC output"
	case 0x02:
		return "DC load"
	case 0x03:
		return "management access"
	case 0x04:
		return "base compatibility"
	case 0x05:
		return "extended compatibility"
	case 0x09:
		return "extended DC output"
	case 0x0a:
		return "extended DC load"
	}
	if t >= 0xc0 {
		return "OEM"
	}
	return ""
}

// ParseRecords decodes the records of a multirecord area that starts at the
// beginning of b, up to the one that ends the list. It returns the records
// it could decode together with the error that stopped it. A record whose
// data checksum is wrong is returned with DataOK false and does not stop the
// walk; a bad header checksum does, as its length cannot be trusted.
func ParseRecords(b []byte) ([]Record, error) {
	var recs []Record
	for {
		if len(b) < RecordHeaderSize {
			return recs, ErrShort
		}
		if checksum(b[:RecordHeaderSize]) != 0 {
			return recs, fmt.Errorf("%w: record %d", ErrChecksum, len(recs))
		}
		n := int(b[2])
		if RecordHeaderSize+n > len(b) {
			return recs, fmt.Errorf("%w: record %d data", ErrShort, len(recs))
		}
		data := b[RecordHeaderSize : RecordHeaderSize+n]
		recs = append(recs, Record{
			Type:      b[0],
			Version:   b[1] & 0x0f,
			EndOfList: b[1]&0x80 != 0,
			DataOK:    checksum(data)+b[3] == 0,
			Data:      data,
		})
		if b[1]&0x80 != 0 {
			return recs, nil
		}
		b = b[RecordHeaderSize+n:]
	}
}
