// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package fru_test

import (
	"testing"

	"src.kyanite.computer/cairn/pkg/fru"
	"src.kyanite.computer/cairn/pkg/fru/frutest"
)

func FuzzParse(f *testing.F) {
	f.Add(fullImage())
	f.Add(fullImage()[:150])
	f.Add([]byte{1, 0, 0, 0, 0, 0, 0, 0xff})
	f.Add(frutest.Info(fru.Product, 0, 0, frutest.ASCII6("ABC"), frutest.BCD("123"), frutest.Binary([]byte{1})))
	f.Fuzz(func(t *testing.T, b []byte) {
		if img, err := fru.Parse(b); err == nil {
			for _, a := range img.Areas {
				if a.Err != nil {
					continue
				}
				if a.Offset < fru.HeaderSize || a.Offset+a.Size > len(b) {
					t.Fatalf("%v at %d size %d outside %d bytes", a.Kind, a.Offset, a.Size, len(b))
				}
				if a.Info != nil {
					for _, fl := range append(append([]fru.Field{}, a.Info.Standard...), a.Info.Custom...) {
						if len(fl.String()) > 2*fl.Len()+1 {
							t.Fatalf("field of %d bytes decoded to %d characters", fl.Len(), len(fl.String()))
						}
					}
				}
			}
		}
		for _, k := range []fru.AreaKind{fru.Chassis, fru.Board, fru.Product} {
			if a, err := fru.ParseInfoArea(b, k); err == nil && a.Size > len(b) {
				t.Fatalf("area of %d bytes in %d", a.Size, len(b))
			}
		}
		recs, _ := fru.ParseRecords(b)
		total := 0
		for _, r := range recs {
			total += fru.RecordHeaderSize + len(r.Data)
		}
		if total > len(b) {
			t.Fatalf("records cover %d of %d bytes", total, len(b))
		}
	})
}
