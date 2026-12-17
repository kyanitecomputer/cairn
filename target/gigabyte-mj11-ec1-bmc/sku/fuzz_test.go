// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package sku_test

import (
	"bytes"
	"testing"

	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku/skutest"
)

func FuzzParse(f *testing.F) {
	f.Add(validImage())
	f.Add(skutest.Image(skutest.XML("", ""), 4096))
	f.Add(skutest.Image(skutest.XML("00:00:00:00:00:00", "zz"), 512))
	f.Add(skutest.Build(4096, skutest.Part{Name: "x", Data: []byte("y")}))
	f.Add(skutest.Build(4096, skutest.Part{Name: sku.XMLEntry, Data: skutest.Gzip(skutest.XML(skutest.DedicatedMAC, ""))}, skutest.Part{Name: "NVRAM_MAC00.dat"}))
	f.Add(skutest.Build(4096, skutest.Part{Name: sku.XMLEntry, Data: []byte("not gzip")}))
	f.Add(bytes.Repeat([]byte{0xff}, 64))
	f.Add([]byte("GIGABYTE"))
	f.Fuzz(func(t *testing.T, img []byte) {
		info, err := sku.Parse(img)
		if err != nil {
			return
		}
		for _, e := range info.Entries {
			if e.Err != nil || e.Empty() {
				continue
			}
			if e.Offset < 0 || e.Length < 0 || e.Offset+e.Length > len(img) || e.Offset+e.Length > sku.MaxImageSize {
				t.Fatalf("entry %+v outside the image of %d bytes", e, len(img))
			}
		}
		if len(info.Entries) > sku.MaxEntries {
			t.Fatalf("%d entries", len(info.Entries))
		}
		for _, n := range []sku.NIC{info.Dedicated, info.Shared} {
			if n.Valid() && (n.MAC[0]&1 != 0 || n.Err != nil) {
				t.Fatalf("accepted unusable MAC %x (err %v)", n.MAC, n.Err)
			}
			if !n.Valid() && n.MAC != [6]byte{} {
				t.Fatalf("invalid NIC with MAC %x", n.MAC)
			}
		}
		again, err := sku.Parse(img)
		if err != nil || again.MAC1() != info.MAC1() || again.MAC2() != info.MAC2() {
			t.Fatalf("Parse is not deterministic: %v", err)
		}
		if got, err := sku.Read(bytes.NewReader(img)); err != nil || got.MAC2() != info.MAC2() {
			t.Fatalf("Read disagrees with Parse: %v", err)
		}
	})
}

func FuzzParseMAC(f *testing.F) {
	for _, s := range []string{skutest.DedicatedMAC, "", "00:00:00:00:00:00", "ff:ff:ff:ff:ff:ff", "0x:00:00:00:00:00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		mac, err := sku.ParseMAC(s)
		if err != nil {
			if mac != ([6]byte{}) {
				t.Fatalf("error with MAC %x", mac)
			}
			return
		}
		if mac == ([6]byte{}) || mac[0]&1 != 0 || len(s) != 17 {
			t.Fatalf("accepted %q as %x", s, mac)
		}
	})
}
