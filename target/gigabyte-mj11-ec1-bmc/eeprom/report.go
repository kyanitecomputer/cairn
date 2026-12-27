// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package eeprom

import (
	"fmt"
	"io"
	"net"
	"strings"

	"src.kyanite.computer/cairn/pkg/fru"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku"
)

// FRUOffsets are the EEPROM offsets the vendor tools keep FRU data at: the
// board FRU, the project FRU and a third area of unknown use. Each is read
// as one [FRUWindow].
var FRUOffsets = []int{0x4000, 0x4400, 0x4800}

// FRUWindow is how much is read at each FRU offset; the vendor's board and
// project FRUs are 1 KiB.
const FRUWindow = 1024

// Report writes the layout of the EEPROM behind r to w. It reads the EEPROM
// and nothing else, and leaves serial numbers, asset tags and custom fields
// out: those show up as their length.
func Report(w io.Writer, r io.ReaderAt) {
	size := Probe(r)
	switch size.Kind {
	case SizeExact:
		fmt.Fprintf(w, "size:   %d bytes (the address wraps at %#x)\n", size.Bytes, size.Bytes)
	case SizeAtLeast:
		fmt.Fprintf(w, "size:   at least %d bytes (no wrap below the 16-bit limit)\n", size.Bytes)
	default:
		fmt.Fprintf(w, "size:   unknown (%s)\n", size.Reason)
	}
	limit := MaxSize
	if size.Kind == SizeExact {
		limit = size.Bytes
	}
	reportSKU(w, r)
	for _, off := range FRUOffsets {
		reportFRU(w, r, off, limit)
	}
}

func reportSKU(w io.Writer, r io.ReaderAt) {
	var hdr [sku.HeaderSize]byte
	if err := readFull(r, hdr[:], 0); err != nil {
		fmt.Fprintf(w, "SKU     @0x0000: unreadable: %v\n", err)
		return
	}
	h, _ := sku.CheckHeader(hdr[:])
	fmt.Fprintf(w, "SKU     @0x0000: header magic %s, length %d (%s), byte sum %s\n",
		okBad(h.MagicOK), h.Length, okBad(h.LengthOK), okBad(h.SumOK))
	if !h.MagicOK || !h.LengthOK || !h.SumOK {
		return
	}
	img := make([]byte, h.Length)
	copy(img, hdr[:])
	if err := readFull(r, img[sku.HeaderSize:], sku.HeaderSize); err != nil {
		fmt.Fprintf(w, "        image unreadable: %v\n", err)
		return
	}
	for _, e := range sku.Entries(img) {
		reportEntry(w, e)
	}
	info, err := sku.Parse(img)
	if err != nil {
		fmt.Fprintf(w, "        content: %v\n", err)
		return
	}
	fmt.Fprintf(w, "        NIC policy %q\n", clean(info.ConfigFile))
	nic(w, "Interface1", info.Dedicated)
	nic(w, "Interface2", info.Shared)
}

// reportEntry lists one table entry, whatever is wrong with it. Names come
// from the EEPROM and are cleaned; offsets and lengths are numbers.
func reportEntry(w io.Writer, e sku.Entry) {
	switch {
	case e.Name == "" && e.Empty():
		return
	case e.Err != nil:
		fmt.Fprintf(w, "        entry %q: offset %#x, %d bytes: BAD, does not fit the image\n", clean(e.Name), e.Offset, e.Length)
	case e.Empty():
		fmt.Fprintf(w, "        entry %q: empty (no data), skipped\n", clean(e.Name))
	default:
		fmt.Fprintf(w, "        entry %q: offset %#x, %d bytes\n", clean(e.Name), e.Offset, e.Length)
	}
}

func nic(w io.Writer, name string, n sku.NIC) {
	switch {
	case n.Valid():
		fmt.Fprintf(w, "        %s (%s): %s\n", name, clean(n.Mode), net.HardwareAddr(n.MAC[:]))
	case n.Err != nil:
		fmt.Fprintf(w, "        %s (%s): unusable MAC (%v)\n", name, clean(n.Mode), n.Err)
	default:
		fmt.Fprintf(w, "        %s (%s): no MAC\n", name, clean(n.Mode))
	}
}

func reportFRU(w io.Writer, r io.ReaderAt, off, limit int) {
	if off >= limit {
		fmt.Fprintf(w, "FRU     @0x%04x: beyond the end of the EEPROM\n", off)
		return
	}
	buf := make([]byte, min(FRUWindow, limit-off))
	if err := readFull(r, buf, int64(off)); err != nil {
		fmt.Fprintf(w, "FRU     @0x%04x: unreadable: %v\n", off, err)
		return
	}
	img, err := fru.Parse(buf)
	if err != nil {
		fmt.Fprintf(w, "FRU     @0x%04x: not an IPMI FRU (%s)\n", off, notFRU(buf, err))
		return
	}
	fmt.Fprintf(w, "FRU     @0x%04x: IPMI FRU, common header ok\n", off)
	if len(img.Areas) == 0 {
		fmt.Fprintf(w, "        no areas\n")
	}
	for _, a := range img.Areas {
		reportArea(w, a)
	}
}

// notFRU says why buf is not a FRU without quoting any of it.
func notFRU(buf []byte, err error) string {
	switch {
	case allBytes(buf, 0xff):
		return "erased, all 0xff"
	case allBytes(buf, 0):
		return "all zero"
	}
	return err.Error()
}

func allBytes(b []byte, v byte) bool {
	for _, c := range b {
		if c != v {
			return false
		}
	}
	return true
}

func reportArea(w io.Writer, a fru.AreaResult) {
	fmt.Fprintf(w, "        %-12s @%#x, %d bytes: ", a.Kind, a.Offset, a.Size)
	switch {
	case a.Err != nil && a.Info == nil && a.Records == nil:
		fmt.Fprintf(w, "unusable (%v)\n", a.Err)
	case a.Kind == fru.InternalUse:
		fmt.Fprintf(w, "format version ok\n")
	case a.Kind == fru.MultiRecord:
		reportRecords(w, a)
	default:
		reportInfo(w, a.Info, a.Err)
	}
}

// shown lists the info area fields whose value may be printed; every other
// field, in particular serial numbers and asset tags, is only measured.
var shown = map[string]bool{"manufacturer": true, "product name": true, "part number": true}

func reportInfo(w io.Writer, a *fru.InfoArea, err error) {
	fmt.Fprintf(w, "checksum %s", okBad(a.ChecksumOK))
	var parts []string
	if a.Kind == fru.Chassis {
		parts = append(parts, fmt.Sprintf("type %#x", a.ChassisType))
	}
	if t, ok := a.Manufactured(); ok {
		parts = append(parts, "manufactured "+t.Format("2006-01-02"))
	}
	for i, name := range fru.FieldNames(a.Kind) {
		if i >= len(a.Standard) {
			break
		}
		f := a.Standard[i]
		if shown[name] {
			parts = append(parts, fmt.Sprintf("%s %q", name, f.String()))
		} else {
			parts = append(parts, fmt.Sprintf("%s <%d bytes>", name, f.Len()))
		}
	}
	for _, f := range a.Custom {
		parts = append(parts, fmt.Sprintf("custom <%d bytes>", f.Len()))
	}
	for _, p := range parts {
		fmt.Fprintf(w, "\n                       %s", p)
	}
	if err != nil {
		fmt.Fprintf(w, "\n                       fields cut short: %v", err)
	}
	fmt.Fprintln(w)
}

func reportRecords(w io.Writer, a fru.AreaResult) {
	fmt.Fprintf(w, "%d records", len(a.Records))
	for _, r := range a.Records {
		name := fru.TypeName(r.Type)
		if name == "" {
			name = "reserved"
		}
		fmt.Fprintf(w, "\n                       type %#02x (%s), %d bytes, data checksum %s", r.Type, name, len(r.Data), okBad(r.DataOK))
	}
	if a.Err != nil {
		fmt.Fprintf(w, "\n                       stopped: %v", a.Err)
	}
	fmt.Fprintln(w)
}

func okBad(ok bool) string {
	if ok {
		return "ok"
	}
	return "BAD"
}

// clean replaces what a terminal could act on in text from the EEPROM.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return '?'
		}
		return r
	}, s)
}
