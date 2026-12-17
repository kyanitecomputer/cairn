// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package skutest builds synthetic SKU EEPROM images for tests and for the
// emulator. The images carry made-up, locally administered addresses and
// nothing of any real unit.
package skutest

import (
	"bytes"
	"compress/gzip"
	"fmt"

	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku"
)

// Synthetic addresses, locally administered and shared by all test images.
const (
	DedicatedMAC = "02:4b:59:00:00:01"
	SharedMAC    = "02:4b:59:00:00:02"
)

// Part is one table entry of an image and its data. A part without data is
// an empty entry, which the vendor images have for NVRAM_MAC00.dat: offset 0,
// length 0.
type Part struct {
	Name string
	Data []byte
}

// XML returns a SKU.xml with the given interface addresses. An empty address
// leaves the MacAddr0 element out.
func XML(dedicated, shared string) []byte {
	nic := func(n int, mode, mac string) string {
		s := fmt.Sprintf("<Interface%d><Mode>%s</Mode>", n, mode)
		if mac != "" {
			s += "<MacAddr0>" + mac + "</MacAddr0>"
		}
		return s + fmt.Sprintf("</Interface%d>", n)
	}
	return []byte(`<?xml version="1.0" encoding="UTF-8"?><GSSKU><Version>1.0</Version>` +
		`<FRU><BoardProductName>TEST-BOARD</BoardProductName></FRU>` +
		`<BoardInfo><Main><ID>0x0000</ID><NIC><ConfigFile>Failover1</ConfigFile>` +
		nic(1, "Dedicated", dedicated) + nic(2, "Shared", shared) +
		`</NIC></Main></BoardInfo></GSSKU>`)
}

// Gzip compresses data the way the vendor tools store sku.xml.gz.
func Gzip(data []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		panic(err) // a bytes.Buffer cannot fail to take the data
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// Image returns an image of size bytes with xml as its sku.xml.gz entry. The
// rest of the EEPROM reads as 0xff, as erased cells do.
func Image(xml []byte, size int) []byte {
	return Build(size, Part{Name: sku.XMLEntry, Data: Gzip(xml)})
}

// Build lays out an image of size bytes with the given parts, in table order,
// each behind the table. It panics if they do not fit, which is a bug in the
// test that asked.
func Build(size int, parts ...Part) []byte {
	if len(parts) > sku.MaxEntries {
		panic("skutest: too many parts")
	}
	img := bytes.Repeat([]byte{0xff}, size)
	dataStart := sku.TableOffset + sku.MaxEntries*sku.EntrySize
	clear(img[:dataStart])
	off := dataStart
	for i, p := range parts {
		if len(p.Name) >= 24 || off+len(p.Data) > size {
			panic("skutest: part does not fit")
		}
		e := img[sku.TableOffset+i*sku.EntrySize:][:sku.EntrySize]
		copy(e, p.Name)
		if len(p.Data) > 0 {
			put24(e[24:], off)
			put24(e[27:], len(p.Data))
			copy(img[off:], p.Data)
			off += len(p.Data)
		}
	}
	copy(img, "GIGABYTE")
	put24(img[9:], off)
	s := 0
	for _, b := range img[:14] {
		s += int(b)
	}
	img[14], img[15] = byte(s), byte(s>>8)
	return img
}

func put24(b []byte, v int) { b[0], b[1], b[2] = byte(v), byte(v>>8), byte(v>>16) }
