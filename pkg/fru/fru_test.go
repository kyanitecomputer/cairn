// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package fru_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"src.kyanite.computer/cairn/pkg/fru"
	"src.kyanite.computer/cairn/pkg/fru/frutest"
)

func TestParseHeader(t *testing.T) {
	good := []byte{1, 0, 1, 2, 3, 4, 0, 0}
	good[7] = 245
	tests := []struct {
		name   string
		in     []byte
		want   error
		offset [5]int
	}{
		{"valid", good, nil, [5]int{0, 8, 16, 24, 32}},
		{"short", good[:7], fru.ErrShort, [5]int{}},
		{"empty", nil, fru.ErrShort, [5]int{}},
		{"erased", bytes.Repeat([]byte{0xff}, 8), fru.ErrVersion, [5]int{}},
		{"zeros", make([]byte, 8), fru.ErrVersion, [5]int{}},
		{"version 2", []byte{2, 0, 0, 0, 0, 0, 0, 0xfe}, fru.ErrVersion, [5]int{}},
		{"reserved nibble set", []byte{0x11, 0, 0, 0, 0, 0, 0, 0xef}, fru.ErrVersion, [5]int{}},
		{"bad checksum", []byte{1, 0, 1, 2, 3, 4, 0, 0}, fru.ErrChecksum, [5]int{}},
		{"no areas", []byte{1, 0, 0, 0, 0, 0, 0, 0xff}, nil, [5]int{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, err := fru.ParseHeader(tc.in)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if err == nil && h.Offsets != tc.offset {
				t.Errorf("offsets = %v, want %v", h.Offsets, tc.offset)
			}
		})
	}
}

func TestFieldString(t *testing.T) {
	tests := []struct {
		name  string
		field []byte
		want  string
		typ   fru.FieldType
		n     int
	}{
		{"text", frutest.Text("MJ11-EC1-OT"), "MJ11-EC1-OT", fru.Text, 11},
		{"empty text", frutest.Empty, "", fru.Text, 0},
		{"binary", frutest.Binary([]byte{0xde, 0xad, 0x01}), "dead01", fru.Binary, 3},
		{"BCD plus", frutest.BCD("12-34.5 6"), "12-34.5 6 ", fru.BCDPlus, 5},
		{"BCD plus even", frutest.BCD("0123"), "0123", fru.BCDPlus, 2},
		{"6-bit ASCII pads to whole bytes", frutest.ASCII6("HELLO WORLD"), "HELLO WORLD ", fru.ASCII6, 9},
		{"6-bit ASCII one char", frutest.ASCII6("A"), "A", fru.ASCII6, 1},
		{"6-bit ASCII two chars", frutest.ASCII6("AB"), "AB", fru.ASCII6, 2},
		{"6-bit ASCII three chars", frutest.ASCII6("ABC"), "ABC ", fru.ASCII6, 3},
		{"6-bit ASCII four chars", frutest.ASCII6("ABCD"), "ABCD", fru.ASCII6, 3},
		{"6-bit ASCII full range", frutest.ASCII6(" !\"#$%&'()*+,-./0123456789:;<=>?@ABCDEFGHIJKLMNOPQRSTUVWXYZ[\\]^_"), " !\"#$%&'()*+,-./0123456789:;<=>?@ABCDEFGHIJKLMNOPQRSTUVWXYZ[\\]^_", fru.ASCII6, 48},
		{"control characters", frutest.Text("a\x1b[2Jb\x00\x7f"), "a?[2Jb??", fru.Text, 8},
		{"Latin-1", frutest.Text("caf\xe9"), "caf\u00e9", fru.Text, 4},
		{"C1 controls", frutest.Text("\x85\x9b"), "??", fru.Text, 2},
		{"reserved BCD nibbles", []byte{0x41, 0xdf}, "???", fru.BCDPlus, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			area := frutest.Info(fru.Chassis, 0x11, 0, tc.field)
			a, err := fru.ParseInfoArea(area, fru.Chassis)
			if err != nil {
				t.Fatal(err)
			}
			f, ok := a.Named("part number")
			if !ok {
				t.Fatal("no part number field")
			}
			if f.Type != tc.typ || f.Len() != tc.n {
				t.Errorf("type %d, %d bytes; want %d, %d", f.Type, f.Len(), tc.typ, tc.n)
			}
			if tc.name == "reserved BCD nibbles" {
				return
			}
			if got := f.String(); got != tc.want {
				t.Errorf("String() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReservedBCD(t *testing.T) {
	f := fru.Field{Type: fru.BCDPlus, Data: []byte{0xdf}}
	if got := f.String(); got != "??" {
		t.Errorf("String() = %q", got)
	}
}

func TestParseInfoAreaBoard(t *testing.T) {
	area := frutest.Info(fru.Board, 25, 7*24*60,
		frutest.Text("GIGABYTE"), frutest.Text("MJ11-EC1-OT"), frutest.Text("SN12345"),
		frutest.Text("PN-1"), frutest.Text("fileid"),
		frutest.Text("custom one"), frutest.Binary([]byte{1, 2, 3}))
	a, err := fru.ParseInfoArea(area, fru.Board)
	if err != nil {
		t.Fatal(err)
	}
	if !a.ChecksumOK || a.Size != len(area) || a.Language != 25 {
		t.Errorf("area = %+v", a)
	}
	if got, _ := a.Named("manufacturer"); got.String() != "GIGABYTE" {
		t.Errorf("manufacturer = %q", got)
	}
	if got, _ := a.Named("product name"); got.String() != "MJ11-EC1-OT" {
		t.Errorf("product name = %q", got)
	}
	if got, _ := a.Named("serial number"); got.Len() != 7 {
		t.Errorf("serial number is %d bytes", got.Len())
	}
	if len(a.Standard) != 5 || len(a.Custom) != 2 || a.Custom[1].Len() != 3 {
		t.Errorf("standard %d, custom %d", len(a.Standard), len(a.Custom))
	}
	tm, ok := a.Manufactured()
	if !ok || !tm.Equal(time.Date(1996, 1, 8, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("Manufactured() = %v, %v", tm, ok)
	}
	if _, ok := a.Named("asset tag"); ok {
		t.Error("a board area has no asset tag")
	}
}

func TestParseInfoAreaProduct(t *testing.T) {
	area := frutest.Info(fru.Product, 0, 0,
		frutest.Text("GIGABYTE"), frutest.ASCII6("G431-MM0-OT"), frutest.BCD("000000000001"),
		frutest.BCD("0100"), frutest.Text("SERIAL"), frutest.Text("TAG"), frutest.Empty)
	a, err := fru.ParseInfoArea(area, fru.Product)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := a.Named("product name"); got.String() != "G431-MM0-OT " {
		t.Errorf("product name = %q", got)
	}
	if got, _ := a.Named("part number"); got.String() != "000000000001" {
		t.Errorf("part number = %q", got)
	}
	if got, _ := a.Named("asset tag"); got.String() != "TAG" {
		t.Errorf("asset tag = %q", got)
	}
	if _, ok := a.Manufactured(); ok {
		t.Error("product areas have no manufacturing time")
	}
}

func TestParseInfoAreaChassis(t *testing.T) {
	area := frutest.Info(fru.Chassis, 17, 0, frutest.Text("01234567"), frutest.Text("CSN"))
	a, err := fru.ParseInfoArea(area, fru.Chassis)
	if err != nil {
		t.Fatal(err)
	}
	if a.ChassisType != 17 || len(a.Standard) != 2 || len(a.Custom) != 0 {
		t.Errorf("area = %+v", a)
	}
}

func TestParseInfoAreaShortFieldList(t *testing.T) {
	area := frutest.Info(fru.Board, 0, 0, frutest.Text("GIGABYTE"))
	a, err := fru.ParseInfoArea(area, fru.Board)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Standard) != 1 {
		t.Errorf("fields = %d, want the one present", len(a.Standard))
	}
	if _, ok := a.Named("serial number"); ok {
		t.Error("absent field reported present")
	}
}

func TestParseInfoAreaErrors(t *testing.T) {
	good := func() []byte {
		return frutest.Info(fru.Board, 0, 0, frutest.Text("A"), frutest.Text("B"), frutest.Text("C"), frutest.Text("D"), frutest.Empty)
	}
	fix := func(a []byte) []byte {
		a[len(a)-1] = 0
		var s byte
		for _, v := range a {
			s += v
		}
		a[len(a)-1] = -s
		return a
	}
	tests := []struct {
		name   string
		mutate func([]byte) []byte
		want   error
		cksum  bool
	}{
		{"valid", func(a []byte) []byte { return a }, nil, true},
		{"bad checksum", func(a []byte) []byte { a[len(a)-1]++; return a }, nil, false},
		{"flipped field byte", func(a []byte) []byte { a[7] ^= 1; return a }, nil, false},
		{"version", func(a []byte) []byte { a[0] = 2; return a }, fru.ErrVersion, false},
		{"zero length", func(a []byte) []byte { a[1] = 0; return a }, fru.ErrRange, false},
		{"length past the data", func(a []byte) []byte { a[1] = 0xff; return a }, fru.ErrRange, false},
		{"empty", func([]byte) []byte { return nil }, fru.ErrShort, false},
		{"field runs past the area", func(a []byte) []byte { a[6] = 0xc0 | 0x3f; return fix(a) }, fru.ErrField, true},
		{"no end marker", func(a []byte) []byte {
			for i := 6; i < len(a)-1; i++ {
				if a[i] == 0xc1 {
					a[i] = 0xc0
				}
			}
			return fix(a)
		}, fru.ErrField, true},
		{"shortest area, field overruns", func([]byte) []byte { return fix([]byte{1, 1, 0, 0, 0, 0, 0x05, 0}) }, fru.ErrField, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a, err := fru.ParseInfoArea(tc.mutate(good()), fru.Board)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if a != nil && a.ChecksumOK != tc.cksum {
				t.Errorf("ChecksumOK = %v, want %v", a.ChecksumOK, tc.cksum)
			}
		})
	}
}

func TestParseInfoAreaWrongKind(t *testing.T) {
	if _, err := fru.ParseInfoArea(frutest.Info(fru.Board, 0, 0), fru.MultiRecord); err == nil {
		t.Error("multirecord decoded as an info area")
	}
}

func TestParseRecords(t *testing.T) {
	r1 := frutest.Record(0x03, false, []byte{1, 2, 3})
	r2 := frutest.Record(0xc0, true, []byte("oem"))
	bad := frutest.Record(0x01, false, []byte{9, 9})
	bad[5]++

	tests := []struct {
		name  string
		in    []byte
		want  error
		types []uint8
		ok    []bool
	}{
		{"two records", append(append([]byte{}, r1...), r2...), nil, []uint8{3, 0xc0}, []bool{true, true}},
		{"data checksum", append(append([]byte{}, bad...), r2...), nil, []uint8{1, 0xc0}, []bool{false, true}},
		{"no end of list", r1, fru.ErrShort, []uint8{3}, []bool{true}},
		{"header checksum", func() []byte { h := append([]byte{}, r2...); h[4]++; return h }(), fru.ErrChecksum, nil, nil},
		{"data cut short", r2[:len(r2)-1], fru.ErrShort, nil, nil},
		{"header cut short", r2[:4], fru.ErrShort, nil, nil},
		{"empty", nil, fru.ErrShort, nil, nil},
		{"empty record", frutest.Record(0x00, true, nil), nil, []uint8{0}, []bool{true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			recs, err := fru.ParseRecords(tc.in)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if len(recs) != len(tc.types) {
				t.Fatalf("%d records, want %d", len(recs), len(tc.types))
			}
			for i, r := range recs {
				if r.Type != tc.types[i] || r.DataOK != tc.ok[i] || r.Version != 2 {
					t.Errorf("record %d = %+v", i, r)
				}
			}
		})
	}
}

func TestTypeName(t *testing.T) {
	for typ, want := range map[uint8]string{0x00: "power supply information", 0x03: "management access", 0xc0: "OEM", 0xff: "OEM", 0x20: ""} {
		if got := fru.TypeName(typ); got != want {
			t.Errorf("TypeName(%#x) = %q, want %q", typ, got, want)
		}
	}
}

func fullImage() []byte {
	return frutest.Image(1024,
		frutest.Layout{Internal: 8, Chassis: 16, Board: 40, Product: 120, Multi: 200},
		[]byte{1, 0, 0, 0, 0, 0, 0, 0},
		frutest.Info(fru.Chassis, 17, 0, frutest.Text("PN"), frutest.Text("SN")),
		frutest.Info(fru.Board, 25, 100, frutest.Text("MFG"), frutest.Text("BOARD"), frutest.Text("SN"), frutest.Text("PN"), frutest.Empty),
		frutest.Info(fru.Product, 25, 0, frutest.Text("MFG"), frutest.Text("PROD"), frutest.Text("PN"), frutest.Text("V"), frutest.Text("SN"), frutest.Text("TAG"), frutest.Empty),
		append(frutest.Record(0x03, false, []byte{1}), frutest.Record(0xc0, true, []byte{2, 3})...),
	)
}

func TestParse(t *testing.T) {
	img, err := fru.Parse(fullImage())
	if err != nil {
		t.Fatal(err)
	}
	var kinds []fru.AreaKind
	for _, a := range img.Areas {
		kinds = append(kinds, a.Kind)
		if a.Err != nil {
			t.Errorf("%v: %v", a.Kind, a.Err)
		}
	}
	want := []fru.AreaKind{fru.InternalUse, fru.Chassis, fru.Board, fru.Product, fru.MultiRecord}
	if len(kinds) != len(want) {
		t.Fatalf("areas = %v", kinds)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Errorf("area %d = %v, want %v", i, kinds[i], want[i])
		}
	}
	if img.Areas[0].Size != 8 || img.Areas[2].Info.Size != img.Areas[2].Size {
		t.Errorf("sizes = %d, %d", img.Areas[0].Size, img.Areas[2].Size)
	}
	if got := len(img.Areas[4].Records); got != 2 {
		t.Errorf("records = %d", got)
	}
}

func TestParseAreaProblems(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(img []byte)
		kind   fru.AreaKind
		want   error
	}{
		{"board checksum is data, not an error", func(img []byte) { img[40+8-1]++ }, fru.Board, nil},
		{"board version", func(img []byte) { img[40] = 3 }, fru.Board, fru.ErrVersion},
		{"internal use version", func(img []byte) { img[8] = 0 }, fru.InternalUse, fru.ErrVersion},
		{"board length overruns the next area", func(img []byte) { img[41] = 20 }, fru.Board, fru.ErrRange},
		{"multirecord cut", func(img []byte) { img[200+2] = 100 }, fru.MultiRecord, fru.ErrChecksum},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := fullImage()
			tc.mutate(b)
			// keep the header valid: only the area is damaged
			img, err := fru.Parse(b)
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range img.Areas {
				if a.Kind == tc.kind {
					if !errors.Is(a.Err, tc.want) {
						t.Errorf("err = %v, want %v", a.Err, tc.want)
					}
					return
				}
			}
			t.Fatal("area missing")
		})
	}
}

func TestParseOffsetsOutsideTheImage(t *testing.T) {
	b := fullImage()[:100] // product at 120 and multirecord at 200 are cut off
	img, err := fru.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range img.Areas {
		if a.Offset >= 100 && !errors.Is(a.Err, fru.ErrRange) {
			t.Errorf("%v at %d: err = %v, want ErrRange", a.Kind, a.Offset, a.Err)
		}
	}
}

func TestParseAreasOutOfOrder(t *testing.T) {
	// the product area before the board area, which the header allows
	img := frutest.Image(256, frutest.Layout{Chassis: 0, Board: 80, Product: 16},
		nil, nil,
		frutest.Info(fru.Board, 0, 0, frutest.Text("A"), frutest.Text("B"), frutest.Text("C"), frutest.Text("D"), frutest.Empty),
		frutest.Info(fru.Product, 0, 0, frutest.Text("A"), frutest.Text("B"), frutest.Text("C"), frutest.Text("D"), frutest.Text("E"), frutest.Text("F"), frutest.Empty),
		nil)
	got, err := fru.Parse(img)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Areas) != 2 || got.Areas[0].Kind != fru.Product || got.Areas[1].Kind != fru.Board {
		t.Fatalf("areas = %+v", got.Areas)
	}
	for _, a := range got.Areas {
		if a.Err != nil {
			t.Errorf("%v: %v", a.Kind, a.Err)
		}
	}
}

func TestParseSameOffsetTwice(t *testing.T) {
	h := []byte{1, 0, 0, 2, 2, 0, 0, 0}
	h[7] = 251
	img := slices.Concat(h, frutest.Info(fru.Board, 0, 0, frutest.Empty))
	got, err := fru.Parse(append(img, make([]byte, 8)...))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Areas) != 2 || got.Areas[0].Err == nil {
		t.Errorf("areas = %+v", got.Areas)
	}
}

func TestParseErasedAndGarbage(t *testing.T) {
	for _, b := range [][]byte{bytes.Repeat([]byte{0xff}, 1024), make([]byte, 1024), []byte(strings.Repeat("GIGABYTE", 20))} {
		if _, err := fru.Parse(b); err == nil {
			t.Errorf("Parse(%.8q...) accepted", b)
		}
	}
}

func TestIdentity(t *testing.T) {
	text := frutest.Text
	chassis := frutest.Info(fru.Chassis, 0x11, 0, text("CP-1"), text("CS-1"))
	board := frutest.Info(fru.Board, 0, 0, text("BoardMfg"), text("Board X"), text("BS-1"), text("BP-1"), frutest.Empty)
	product := frutest.Info(fru.Product, 0, 0, text("ProdMfg"), text("Product Y  "), text("PP-1"), frutest.Empty, text("PS-1"), text("tag"), frutest.Empty)
	emptyProduct := frutest.Info(fru.Product, 0, 0, frutest.Empty, frutest.Empty, frutest.Empty, frutest.Empty, frutest.Empty)
	l := frutest.Layout{Chassis: 8, Board: 24, Product: 80}
	tests := []struct {
		name                    string
		chassis, board, product []byte
		want                    fru.Identity
	}{
		{"all areas, the product wins", chassis, board, product,
			fru.Identity{Manufacturer: "ProdMfg", Model: "Product Y", PartNumber: "PP-1", SerialNumber: "PS-1", AssetTag: "tag"}},
		{"board and chassis", chassis, board, nil,
			fru.Identity{Manufacturer: "BoardMfg", Model: "Board X", PartNumber: "BP-1", SerialNumber: "BS-1"}},
		{"chassis only", chassis, nil, nil,
			fru.Identity{PartNumber: "CP-1", SerialNumber: "CS-1"}},
		{"an empty product falls through", chassis, board, emptyProduct,
			fru.Identity{Manufacturer: "BoardMfg", Model: "Board X", PartNumber: "BP-1", SerialNumber: "BS-1"}},
		{"no areas", nil, nil, nil, fru.Identity{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			img, err := fru.Parse(frutest.Image(512, l, nil, tt.chassis, tt.board, tt.product, nil))
			if err != nil {
				t.Fatal(err)
			}
			if got := img.Identity(); got != tt.want {
				t.Errorf("Identity = %+v, want %+v", got, tt.want)
			}
		})
	}
}
