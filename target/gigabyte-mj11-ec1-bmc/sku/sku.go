// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package sku reads the board identity of the Gigabyte MJ11-EC1 from its SKU
// image, which the vendor firmware keeps at the start of the I2C EEPROM on
// I2C8 (7-bit address 0x51).
//
// The layout is the one the vendor tools skupioneer and skurw read:
//
//	[0:8]    "GIGABYTE"
//	[8]      0
//	[9:12]   total image length including this header, 24 bits little endian
//	[12:14]  unknown, zero on the units seen
//	[14:16]  byte sum of [0:14], 16 bits little endian
//	[16:32]  unknown, zero on the units seen
//	[32:]    up to 7 entries of 32 bytes, then the entries' data:
//	         [0:24]  name, NUL padded
//	         [24:27] offset of the data in the image, 24 bits little endian
//	         [27:30] length of the data, 24 bits little endian
//	         [30:32] unknown
//
// The entry named "sku.xml.gz" is a gzip file holding SKU.xml, whose
// BoardInfo/Main/NIC element carries the factory MAC addresses. The input is
// untrusted hardware data, so every length is bounded before it is used.
package sku

import (
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
)

// Image layout constants.
const (
	// HeaderSize is the size of the image header.
	HeaderSize = 16
	// TableOffset is where the entry table starts.
	TableOffset = 32
	// EntrySize is the size of one table entry.
	EntrySize = 32
	// MaxEntries is the number of table entries the vendor tools read.
	MaxEntries = 7

	// MaxImageSize bounds the image length. The board FRU starts at EEPROM
	// offset 0x4000, so the SKU image cannot be longer.
	MaxImageSize = 0x4000
	// MaxXMLSize bounds the inflated SKU.xml; the vendor tools use 10 KiB.
	MaxXMLSize = 64 << 10

	// XMLEntry is the name of the entry that holds the gzipped SKU.xml.
	XMLEntry = "sku.xml.gz"

	magic        = "GIGABYTE"
	nameSize     = 24
	checksumSize = 14
	maxUint24    = 1<<24 - 1
)

// Errors returned by [Parse] and [Read].
var (
	// ErrShort reports an image or header that is too short.
	ErrShort = errors.New("sku: image too short")
	// ErrMagic reports a header that does not start with "GIGABYTE".
	ErrMagic = errors.New("sku: bad magic")
	// ErrChecksum reports a header whose byte sum does not match.
	ErrChecksum = errors.New("sku: bad header checksum")
	// ErrLength reports a total length outside what an image can have.
	ErrLength = errors.New("sku: bad image length")
	// ErrEntry reports a table entry that does not fit the image.
	ErrEntry = errors.New("sku: bad table entry")
	// ErrNoXML reports an image without a "sku.xml.gz" entry.
	ErrNoXML = errors.New("sku: no sku.xml.gz entry")
	// ErrXML reports an XML entry that is not valid gzip or XML.
	ErrXML = errors.New("sku: bad sku.xml")
	// ErrXMLTooLarge reports an XML entry that inflates beyond [MaxXMLSize].
	ErrXMLTooLarge = errors.New("sku: sku.xml too large")
)

// Entry is one table entry.
type Entry struct {
	// Name is the entry name, without its NUL padding.
	Name string
	// Offset and Length locate the entry data in the image. An entry with
	// no data has length zero, and the offset is then meaningless.
	Offset, Length int
	// Err is set, wrapping [ErrEntry], when the entry does not fit the
	// image. Other entries are still usable.
	Err error
}

// Empty reports whether the entry names no data. Units have been seen with
// such entries, for example "NVRAM_MAC00.dat" at offset 0 with length 0.
func (e Entry) Empty() bool { return e.Length == 0 }

// NIC is one network interface of the SKU.
type NIC struct {
	// Mode is the interface's Mode element, "Dedicated" or "Shared".
	Mode string
	// MAC is the interface's MacAddr0. It is all zero when the image has no
	// usable address, for which Err gives the reason.
	MAC [6]byte
	// Err is set when the element was there but unusable.
	Err error
}

// Valid reports whether the interface has a usable MAC address.
func (n NIC) Valid() bool { return n.MAC != [6]byte{} }

// Info is what [Parse] extracts from an image.
type Info struct {
	// Entries lists the table entries, including those with an Err and
	// those without data.
	Entries []Entry
	// ConfigFile is the NIC failover policy, for example "Failover1".
	ConfigFile string
	// Dedicated is Interface1 and Shared is Interface2. The vendor tools
	// take them by position, whatever their Mode says. The sticker at the
	// board's dedicated BMC port carries Interface1's address, which makes
	// the Mode labels right for the hardware.
	Dedicated, Shared NIC
}

// MAC2 is the address of AST2500 MAC2, the RGMII port with the RTL8211E PHY:
// the dedicated management port. Confirmed by the label on the board.
func (i Info) MAC2() [6]byte { return i.Dedicated.MAC }

// MAC1 is the address of AST2500 MAC1, the NC-SI port shared with the host,
// which gets Interface2's address.
func (i Info) MAC1() [6]byte { return i.Shared.MAC }

type document struct {
	XMLName xml.Name `xml:"GSSKU"`
	NIC     struct {
		ConfigFile string `xml:"ConfigFile"`
		Interface1 nicXML `xml:"Interface1"`
		Interface2 nicXML `xml:"Interface2"`
	} `xml:"BoardInfo>Main>NIC"`
}

type nicXML struct {
	Mode    string `xml:"Mode"`
	MacAddr string `xml:"MacAddr0"`
}

// Read reads the SKU image at the start of r, which is the EEPROM, and
// parses it. It reads the header first so that a missing or foreign EEPROM
// costs one short read.
func Read(r io.ReaderAt) (Info, error) {
	var hdr [HeaderSize]byte
	if n, err := r.ReadAt(hdr[:], 0); n != len(hdr) {
		return Info{}, readError("header", err)
	}
	total, err := parseHeader(hdr[:])
	if err != nil {
		return Info{}, err
	}
	img := make([]byte, total)
	copy(img, hdr[:])
	if n, err := r.ReadAt(img[HeaderSize:], HeaderSize); n != len(img)-HeaderSize {
		return Info{}, readError("image", err)
	}
	return Parse(img)
}

// readError reports a short read: ErrShort when the EEPROM ended, the
// device's own error when the bus failed.
func readError(what string, err error) error {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: reading the %s", ErrShort, what)
	}
	return fmt.Errorf("sku: reading the %s: %w", what, err)
}

// parseHeader validates the header and returns the total image length.
func parseHeader(hdr []byte) (int, error) {
	if len(hdr) < HeaderSize {
		return 0, ErrShort
	}
	if sum(hdr[:checksumSize]) != uint16(hdr[14])|uint16(hdr[15])<<8 {
		return 0, ErrChecksum
	}
	if string(hdr[:len(magic)]) != magic {
		return 0, ErrMagic
	}
	total := le24(hdr[9:])
	if total < TableOffset+EntrySize || total > MaxImageSize {
		return 0, fmt.Errorf("%w: %d bytes", ErrLength, total)
	}
	return total, nil
}

// Parse validates img and extracts its identity. Bytes after the image's own
// length are ignored.
func Parse(img []byte) (Info, error) {
	total, err := parseHeader(img)
	if err != nil {
		return Info{}, err
	}
	if len(img) < total {
		return Info{}, fmt.Errorf("%w: %d of %d bytes", ErrShort, len(img), total)
	}
	img = img[:total]

	var info Info
	info.Entries = Entries(img)
	var gz []byte
	var haveXML bool
	for i, e := range info.Entries {
		if e.Name != XMLEntry || haveXML {
			continue
		}
		if e.Err != nil {
			return Info{}, fmt.Errorf("entry %d: %w", i, e.Err)
		}
		haveXML = true
		if !e.Empty() {
			gz = img[e.Offset : e.Offset+e.Length]
		}
	}
	if !haveXML {
		return Info{}, ErrNoXML
	}
	doc, err := parseXML(gz)
	if err != nil {
		return Info{}, err
	}
	info.ConfigFile = doc.NIC.ConfigFile
	info.Dedicated = newNIC(doc.NIC.Interface1)
	info.Shared = newNIC(doc.NIC.Interface2)
	return info, nil
}

// HeaderInfo is the outcome of each check on an image header.
type HeaderInfo struct {
	// MagicOK reports whether the header starts with "GIGABYTE".
	MagicOK bool
	// Length is the total image length the header declares.
	Length int
	// LengthOK reports whether Length is within what an image can have.
	LengthOK bool
	// SumOK reports whether the header byte sum matches.
	SumOK bool
}

// CheckHeader runs every header check on hdr, which has to hold at least
// [HeaderSize] bytes, and reports each result, where [Parse] stops at the
// first failure.
func CheckHeader(hdr []byte) (HeaderInfo, error) {
	if len(hdr) < HeaderSize {
		return HeaderInfo{}, ErrShort
	}
	h := HeaderInfo{
		MagicOK: string(hdr[:len(magic)]) == magic,
		Length:  le24(hdr[9:]),
		SumOK:   sum(hdr[:checksumSize]) == uint16(hdr[14])|uint16(hdr[15])<<8,
	}
	h.LengthOK = h.Length >= TableOffset+EntrySize && h.Length <= MaxImageSize
	return h, nil
}

// Entries walks the entry table of img, whose length is the image length,
// and returns every entry that has a name or data. An entry that does not fit
// the image has its Err set and does not stop the walk: only the entry that
// holds SKU.xml matters to the identity, the others are reported.
func Entries(img []byte) []Entry {
	var entries []Entry
	for i := range MaxEntries {
		off := TableOffset + i*EntrySize
		if off+EntrySize > len(img) {
			break
		}
		entries = append(entries, parseEntry(img[off:off+EntrySize], len(img)))
	}
	return entries
}

// parseEntry decodes one table entry. Unused entries are all zero. An entry
// without data (length zero) needs no place in the image, whatever its offset;
// one with data must lie behind the table, inside the image.
func parseEntry(b []byte, total int) Entry {
	name := b[:nameSize]
	if i := bytes.IndexByte(name, 0); i >= 0 {
		name = name[:i]
	}
	e := Entry{Name: string(name), Offset: le24(b[24:]), Length: le24(b[27:])}
	if e.Empty() {
		return e
	}
	if e.Offset < TableOffset+MaxEntries*EntrySize || e.Offset+e.Length > total {
		e.Err = fmt.Errorf("%w: %q at %d, length %d, image %d bytes", ErrEntry, e.Name, e.Offset, e.Length, total)
	}
	return e
}

// parseXML inflates and decodes SKU.xml. Only the first gzip member is read,
// as the entry may be padded.
func parseXML(gz []byte) (*document, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrXML, err)
	}
	zr.Multistream(false)
	raw, err := io.ReadAll(io.LimitReader(zr, MaxXMLSize+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrXML, err)
	}
	if len(raw) > MaxXMLSize {
		return nil, ErrXMLTooLarge
	}
	var doc document
	if err := xml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrXML, err)
	}
	return &doc, nil
}

func newNIC(x nicXML) NIC {
	n := NIC{Mode: x.Mode}
	if x.MacAddr == "" {
		return n
	}
	mac, err := ParseMAC(x.MacAddr)
	if err != nil {
		n.Err = err
		return n
	}
	n.MAC = mac
	return n
}

// ParseMAC parses a station address written as six colon separated hex
// pairs. It rejects the all-zero address, which the vendor tools skip, and
// group addresses, which no port can have.
func ParseMAC(s string) ([6]byte, error) {
	var mac [6]byte
	if len(s) != 17 {
		return mac, fmt.Errorf("sku: MAC %q is not xx:xx:xx:xx:xx:xx", s)
	}
	for i := range mac {
		if i > 0 && s[3*i-1] != ':' {
			return [6]byte{}, fmt.Errorf("sku: MAC %q is not xx:xx:xx:xx:xx:xx", s)
		}
		hi, ok1 := hexVal(s[3*i])
		lo, ok2 := hexVal(s[3*i+1])
		if !ok1 || !ok2 {
			return [6]byte{}, fmt.Errorf("sku: MAC %q has a non-hex digit", s)
		}
		mac[i] = hi<<4 | lo
	}
	switch {
	case mac == [6]byte{}:
		return [6]byte{}, errors.New("sku: MAC is all zero")
	case mac[0]&1 != 0:
		return [6]byte{}, fmt.Errorf("sku: MAC %q is a group address", s)
	}
	return mac, nil
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func sum(b []byte) uint16 {
	var s uint16
	for _, v := range b {
		s += uint16(v)
	}
	return s
}

func le24(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }
