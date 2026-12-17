// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package sku_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku/skutest"
)

var (
	macDedicated = [6]byte{0x02, 0x4b, 0x59, 0x00, 0x00, 0x01}
	macShared    = [6]byte{0x02, 0x4b, 0x59, 0x00, 0x00, 0x02}
)

func validImage() []byte {
	return skutest.Image(skutest.XML(skutest.DedicatedMAC, skutest.SharedMAC), 4096)
}

// fixSum recomputes the header checksum after a test changed the header.
func fixSum(img []byte) {
	var s int
	for _, b := range img[:14] {
		s += int(b)
	}
	img[14], img[15] = byte(s), byte(s>>8)
}

func TestParse(t *testing.T) {
	info, err := sku.Parse(validImage())
	if err != nil {
		t.Fatal(err)
	}
	if info.Dedicated.MAC != macDedicated || info.Shared.MAC != macShared {
		t.Errorf("MACs = %x, %x", info.Dedicated.MAC, info.Shared.MAC)
	}
	if info.Dedicated.Mode != "Dedicated" || info.Shared.Mode != "Shared" {
		t.Errorf("modes = %q, %q", info.Dedicated.Mode, info.Shared.Mode)
	}
	if info.ConfigFile != "Failover1" {
		t.Errorf("ConfigFile = %q", info.ConfigFile)
	}
	if info.MAC1() != macShared || info.MAC2() != macDedicated {
		t.Errorf("MAC1/MAC2 = %x/%x, want the shared/dedicated interface", info.MAC1(), info.MAC2())
	}
	if len(info.Entries) != sku.MaxEntries || info.Entries[0].Name != sku.XMLEntry {
		t.Errorf("entries = %+v", info.Entries)
	}
}

func TestParseTrailingBytesIgnored(t *testing.T) {
	img := append(validImage(), 0xde, 0xad)
	if _, err := sku.Parse(img); err != nil {
		t.Fatal(err)
	}
}

func TestParseHeaderErrors(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(img []byte) []byte
		want   error
	}{
		{"empty", func([]byte) []byte { return nil }, sku.ErrShort},
		{"short header", func(img []byte) []byte { return img[:15] }, sku.ErrShort},
		{"erased EEPROM", func(img []byte) []byte { return bytes.Repeat([]byte{0xff}, len(img)) }, sku.ErrChecksum},
		{"flipped magic byte", func(img []byte) []byte { img[3] ^= 0x20; fixSum(img); return img }, sku.ErrMagic},
		{"flipped length byte", func(img []byte) []byte { img[9]++; return img }, sku.ErrChecksum},
		{"flipped checksum", func(img []byte) []byte { img[14] ^= 1; return img }, sku.ErrChecksum},
		{"length zero", func(img []byte) []byte { img[9], img[10], img[11] = 0, 0, 0; fixSum(img); return img }, sku.ErrLength},
		{"length below one entry", func(img []byte) []byte { img[9], img[10], img[11] = 63, 0, 0; fixSum(img); return img }, sku.ErrLength},
		{"length above the SKU area", func(img []byte) []byte {
			img[9], img[10], img[11] = 0x01, 0x40, 0
			fixSum(img)
			return img
		}, sku.ErrLength},
		{"length of 16 MiB", func(img []byte) []byte { img[9], img[10], img[11] = 0xff, 0xff, 0xff; fixSum(img); return img }, sku.ErrLength},
		{"image shorter than its length", func(img []byte) []byte { return img[:300] }, sku.ErrShort},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := sku.Parse(tc.mutate(validImage()))
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestParseEntryErrors(t *testing.T) {
	entry := func(img []byte, i int) []byte { return img[sku.TableOffset+i*sku.EntrySize:][:sku.EntrySize] }
	tests := []struct {
		name   string
		mutate func(img []byte)
		want   error
	}{
		{"data inside the table", func(img []byte) { entry(img, 0)[24] = 64 }, sku.ErrEntry},
		{"data inside the header", func(img []byte) { entry(img, 0)[24], entry(img, 0)[25] = 0, 0 }, sku.ErrEntry},
		{"length runs past the image", func(img []byte) { entry(img, 0)[29] = 0x10 }, sku.ErrEntry},
		{"offset past the image", func(img []byte) { entry(img, 0)[26] = 0x20 }, sku.ErrEntry},
		{"xml entry renamed", func(img []byte) { entry(img, 0)[0] = 'S' }, sku.ErrNoXML},
		{"xml entry name unterminated", func(img []byte) { copy(entry(img, 0)[:24], bytes.Repeat([]byte{'a'}, 24)) }, sku.ErrNoXML},
		{"empty xml entry", func(img []byte) { entry(img, 0)[27], entry(img, 0)[28], entry(img, 0)[29] = 0, 0, 0 }, sku.ErrXML},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			img := validImage()
			tc.mutate(img)
			_, err := sku.Parse(img)
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestParseEntryOrder(t *testing.T) {
	xmlA := skutest.XML(skutest.DedicatedMAC, "")
	xmlB := skutest.XML("02:00:00:00:0b:0b", "")
	img := skutest.Build(4096,
		skutest.Part{Name: "other", Data: []byte("data")},
		skutest.Part{Name: sku.XMLEntry, Data: skutest.Gzip(xmlA)},
		skutest.Part{Name: sku.XMLEntry, Data: skutest.Gzip(xmlB)},
	)
	info, err := sku.Parse(img)
	if err != nil {
		t.Fatal(err)
	}
	if info.Dedicated.MAC != macDedicated {
		t.Errorf("MAC = %x, want the first sku.xml.gz entry's", info.Dedicated.MAC)
	}
	if got := len(info.Entries); got != 7 || info.Entries[0].Name != "other" || info.Entries[1].Name != sku.XMLEntry {
		t.Errorf("entries = %+v", info.Entries)
	}
}

func TestParseXMLErrors(t *testing.T) {
	bomb := skutest.Gzip(bytes.Repeat([]byte{'<'}, 2<<20))
	good := skutest.Gzip(skutest.XML(skutest.DedicatedMAC, skutest.SharedMAC))
	tests := []struct {
		name string
		data []byte
		want error
	}{
		{"not gzip", []byte("<GSSKU></GSSKU>"), sku.ErrXML},
		{"truncated gzip", good[:len(good)/2], sku.ErrXML},
		{"corrupt gzip", append(append([]byte{}, good[:len(good)-6]...), 0, 0, 0, 0, 0, 0), sku.ErrXML},
		{"decompression bomb", bomb, sku.ErrXMLTooLarge},
		{"not xml", skutest.Gzip([]byte("hello")), sku.ErrXML},
		{"truncated xml", skutest.Gzip(skutest.XML(skutest.DedicatedMAC, skutest.SharedMAC)[:100]), sku.ErrXML},
		{"wrong root", skutest.Gzip([]byte(`<Other><BoardInfo/></Other>`)), sku.ErrXML},
		{"unknown encoding", skutest.Gzip([]byte(`<?xml version="1.0" encoding="UTF-16"?><GSSKU/>`)), sku.ErrXML},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			img := skutest.Build(1<<14-1, skutest.Part{Name: sku.XMLEntry, Data: tc.data})
			_, err := sku.Parse(img)
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestParseGzipTrailer(t *testing.T) {
	gz := skutest.Gzip(skutest.XML(skutest.DedicatedMAC, skutest.SharedMAC))
	gz = append(gz, bytes.Repeat([]byte{0xff}, 40)...)
	img := skutest.Build(4096, skutest.Part{Name: sku.XMLEntry, Data: gz})
	if _, err := sku.Parse(img); err != nil {
		t.Errorf("padding after the gzip stream: %v", err)
	}
}

func TestParseXMLInflatedAtTheLimit(t *testing.T) {
	pad := func(n int) []byte {
		doc := skutest.XML(skutest.DedicatedMAC, skutest.SharedMAC)
		fill := n - len(doc) - len("<!---->")
		return append(doc, []byte("<!--"+strings.Repeat("x", fill)+"-->")...)
	}
	for _, tc := range []struct {
		size int
		want error
	}{
		{sku.MaxXMLSize, nil},
		{sku.MaxXMLSize + 1, sku.ErrXMLTooLarge},
	} {
		img := skutest.Image(pad(tc.size), 4096)
		if _, err := sku.Parse(img); !errors.Is(err, tc.want) {
			t.Errorf("%d byte XML: err = %v, want %v", tc.size, err, tc.want)
		}
	}
}

func TestParseNIC(t *testing.T) {
	tests := []struct {
		name       string
		dedicated  string
		shared     string
		wantDed    [6]byte
		wantShared [6]byte
		errDed     bool
		errShared  bool
	}{
		{"both", skutest.DedicatedMAC, skutest.SharedMAC, macDedicated, macShared, false, false},
		{"upper case", "02:4B:59:00:00:01", skutest.SharedMAC, macDedicated, macShared, false, false},
		{"element missing", "", skutest.SharedMAC, [6]byte{}, macShared, false, false},
		{"zero MAC is skipped", "00:00:00:00:00:00", skutest.SharedMAC, [6]byte{}, macShared, true, false},
		{"group address", "01:00:5e:00:00:01", "ff:ff:ff:ff:ff:ff", [6]byte{}, [6]byte{}, true, true},
		{"dashes", "02-4b-59-00-00-01", skutest.SharedMAC, [6]byte{}, macShared, true, false},
		{"short", "02:4b:59:00:00", skutest.SharedMAC, [6]byte{}, macShared, true, false},
		{"long", "02:4b:59:00:00:01:02", skutest.SharedMAC, [6]byte{}, macShared, true, false},
		{"not hex", "02:4b:59:00:00:0g", "xx", [6]byte{}, [6]byte{}, true, true},
		{"whitespace", " 02:4b:59:00:00:01", skutest.SharedMAC, [6]byte{}, macShared, true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info, err := sku.Parse(skutest.Image(skutest.XML(tc.dedicated, tc.shared), 4096))
			if err != nil {
				t.Fatal(err)
			}
			if info.Dedicated.MAC != tc.wantDed || info.Shared.MAC != tc.wantShared {
				t.Errorf("MACs = %x, %x; want %x, %x", info.Dedicated.MAC, info.Shared.MAC, tc.wantDed, tc.wantShared)
			}
			if (info.Dedicated.Err != nil) != tc.errDed || (info.Shared.Err != nil) != tc.errShared {
				t.Errorf("errors = %v, %v", info.Dedicated.Err, info.Shared.Err)
			}
			if info.Dedicated.Valid() != (tc.wantDed != [6]byte{}) {
				t.Error("Valid() disagrees with the MAC")
			}
		})
	}
}

func TestParseWithoutNIC(t *testing.T) {
	img := skutest.Image([]byte(`<GSSKU><BoardInfo><Main></Main></BoardInfo></GSSKU>`), 4096)
	info, err := sku.Parse(img)
	if err != nil {
		t.Fatal(err)
	}
	if info.Dedicated.Valid() || info.Shared.Valid() || info.ConfigFile != "" {
		t.Errorf("info = %+v", info)
	}
}

func TestParseMAC(t *testing.T) {
	tests := []struct {
		in   string
		want [6]byte
		ok   bool
	}{
		{"02:4b:59:00:00:01", macDedicated, true},
		{"fe:ff:ff:ff:ff:fe", [6]byte{0xfe, 0xff, 0xff, 0xff, 0xff, 0xfe}, true},
		{"D8:5E:D3:12:3F:13", [6]byte{0xd8, 0x5e, 0xd3, 0x12, 0x3f, 0x13}, true},
		{"", [6]byte{}, false},
		{"00:00:00:00:00:00", [6]byte{}, false},
		{"03:00:00:00:00:01", [6]byte{}, false},
		{"02:4b:59:00:00:0", [6]byte{}, false},
		{"02;4b:59:00:00:01", [6]byte{}, false},
		{"02:4b:59:00:00:01\n", [6]byte{}, false},
		{"0x:4b:59:00:00:01", [6]byte{}, false},
	}
	for _, tc := range tests {
		got, err := sku.ParseMAC(tc.in)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("ParseMAC(%q) = %x, %v; want %x, ok=%v", tc.in, got, err, tc.want, tc.ok)
		}
	}
}

// countingReader records how much of the EEPROM was read.
type countingReader struct {
	r     io.ReaderAt
	calls []int
	err   error
}

func (c *countingReader) ReadAt(p []byte, off int64) (int, error) {
	c.calls = append(c.calls, len(p))
	if c.err != nil {
		return 0, c.err
	}
	return c.r.ReadAt(p, off)
}

func TestRead(t *testing.T) {
	img := validImage()
	info, err := sku.Read(bytes.NewReader(img))
	if err != nil {
		t.Fatal(err)
	}
	if info.MAC2() != macDedicated {
		t.Errorf("MAC2 = %x", info.MAC2())
	}
}

func TestReadStopsAtTheHeader(t *testing.T) {
	bad := bytes.Repeat([]byte{0xff}, 1<<16)
	hugeLen := validImage()
	hugeLen[9], hugeLen[10], hugeLen[11] = 0xff, 0xff, 0xff
	fixSum(hugeLen)

	tests := []struct {
		name   string
		eeprom []byte
		want   error
	}{
		{"erased", bad, sku.ErrChecksum},
		{"absurd length", hugeLen, sku.ErrLength},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &countingReader{r: bytes.NewReader(tc.eeprom)}
			if _, err := sku.Read(c); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if len(c.calls) != 1 || c.calls[0] != sku.HeaderSize {
				t.Errorf("reads = %v, want one header read", c.calls)
			}
		})
	}
}

func TestReadErrors(t *testing.T) {
	img := validImage()
	total := int(img[9]) | int(img[10])<<8 | int(img[11])<<16
	boom := errors.New("bus error")
	tests := []struct {
		name string
		r    io.ReaderAt
		want error
	}{
		{"read error", &countingReader{err: boom}, boom},
		{"EEPROM shorter than the header", bytes.NewReader(img[:8]), sku.ErrShort},
		{"EEPROM shorter than the image", bytes.NewReader(img[:total-1]), sku.ErrShort},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := sku.Read(tc.r); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestLoad(t *testing.T) {
	fallback := [6]byte{0x02, 0, 0, 0, 0, 0x99}
	good := bytes.NewReader(validImage())
	onlyShared := bytes.NewReader(skutest.Image(skutest.XML("", skutest.SharedMAC), 4096))
	broken := bytes.NewReader(bytes.Repeat([]byte{0xff}, 4096))
	openErr := errors.New("no bus")

	tests := []struct {
		name       string
		r          io.ReaderAt
		err        error
		wantMgmt   [6]byte
		wantSource sku.Source
		wantMAC1   [6]byte
		wantMAC2   [6]byte
		wantErr    bool
	}{
		{"EEPROM", good, nil, macDedicated, sku.FromSKU, macShared, macDedicated, false},
		{"SKU has only the shared MAC", onlyShared, nil, fallback, sku.FromFallback, macShared, [6]byte{}, false},
		{"corrupt EEPROM", broken, nil, fallback, sku.FromFallback, [6]byte{}, [6]byte{}, true},
		{"EEPROM did not open", nil, openErr, fallback, sku.FromFallback, [6]byte{}, [6]byte{}, true},
		{"open error wins over a reader", good, openErr, fallback, sku.FromFallback, [6]byte{}, [6]byte{}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id := sku.Load(tc.r, tc.err, fallback)
			if id.Mgmt != tc.wantMgmt || id.MgmtSource != tc.wantSource {
				t.Errorf("Mgmt = %x from %q, want %x from %q", id.Mgmt, id.MgmtSource, tc.wantMgmt, tc.wantSource)
			}
			if id.MAC1 != tc.wantMAC1 || id.MAC2 != tc.wantMAC2 {
				t.Errorf("MAC1/MAC2 = %x/%x, want %x/%x", id.MAC1, id.MAC2, tc.wantMAC1, tc.wantMAC2)
			}
			if (id.Err != nil) != tc.wantErr {
				t.Errorf("Err = %v, want error: %v", id.Err, tc.wantErr)
			}
		})
	}
}

func TestCheckHeader(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(img []byte)
		want   sku.HeaderInfo
	}{
		{"valid", func([]byte) {}, sku.HeaderInfo{MagicOK: true, LengthOK: true, SumOK: true}},
		{"magic", func(img []byte) { img[0] = 'g'; fixSum(img) }, sku.HeaderInfo{LengthOK: true, SumOK: true}},
		{"sum", func(img []byte) { img[14]++ }, sku.HeaderInfo{MagicOK: true, LengthOK: true}},
		{"length", func(img []byte) { img[9], img[10], img[11] = 5, 0, 0; fixSum(img) }, sku.HeaderInfo{MagicOK: true, SumOK: true, Length: 5}},
		{"everything", func(img []byte) { copy(img[:16], bytes.Repeat([]byte{0xff}, 16)) }, sku.HeaderInfo{Length: 1<<24 - 1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			img := validImage()
			tc.mutate(img)
			got, err := sku.CheckHeader(img[:16])
			if err != nil {
				t.Fatal(err)
			}
			if tc.want.Length == 0 {
				tc.want.Length = got.Length // the valid image's own length
			}
			if got != tc.want {
				t.Errorf("CheckHeader = %+v, want %+v", got, tc.want)
			}
		})
	}
	if _, err := sku.CheckHeader(make([]byte, 15)); !errors.Is(err, sku.ErrShort) {
		t.Errorf("short header: err = %v", err)
	}
}

func TestEntriesKeepsTheOnesAfterABadOne(t *testing.T) {
	img := validImage()
	e := img[sku.TableOffset+2*sku.EntrySize:][:sku.EntrySize]
	copy(e, "bad")
	e[24], e[27] = 1, 1 // data inside the table
	total := int(img[9]) | int(img[10])<<8 | int(img[11])<<16
	entries := sku.Entries(img[:total])
	if len(entries) != sku.MaxEntries || entries[0].Name != sku.XMLEntry || entries[0].Err != nil {
		t.Fatalf("Entries = %+v", entries)
	}
	if !errors.Is(entries[2].Err, sku.ErrEntry) || entries[2].Name != "bad" {
		t.Errorf("entry 2 = %+v, want the bad entry with its error", entries[2])
	}
	for i, e := range entries {
		if i != 2 && e.Err != nil {
			t.Errorf("entry %d has error %v", i, e.Err)
		}
	}
}

// vendorImage mirrors what a unit of the board has: the SKU entry followed by
// four more, one of which, NVRAM_MAC00.dat, is declared with no data.
func vendorImage(t *testing.T, mutate func(img []byte)) []byte {
	t.Helper()
	img := skutest.Build(1664,
		skutest.Part{Name: sku.XMLEntry, Data: skutest.Gzip(skutest.XML(skutest.DedicatedMAC, skutest.SharedMAC))},
		skutest.Part{Name: "other.bin", Data: []byte("data")},
		skutest.Part{Name: "x.dat", Data: []byte("data")},
		skutest.Part{Name: "y.dat", Data: []byte("data")},
		skutest.Part{Name: "NVRAM_MAC00.dat"},
	)
	if mutate != nil {
		mutate(img)
	}
	return img
}

func TestParseSkipsEmptyEntries(t *testing.T) {
	info, err := sku.Parse(vendorImage(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if info.MAC2() != macDedicated || info.MAC1() != macShared {
		t.Errorf("MACs = %x, %x", info.MAC2(), info.MAC1())
	}
	var nvram *sku.Entry
	for i, e := range info.Entries {
		if e.Name == "NVRAM_MAC00.dat" {
			nvram = &info.Entries[i]
		}
	}
	if nvram == nil || !nvram.Empty() || nvram.Offset != 0 || nvram.Err != nil {
		t.Errorf("NVRAM_MAC00.dat entry = %+v, want empty with no error", nvram)
	}
}

func TestParseToleratesABadEntryThatIsNotTheXML(t *testing.T) {
	entry := func(img []byte, i int) []byte { return img[sku.TableOffset+i*sku.EntrySize:][:sku.EntrySize] }
	tests := []struct {
		name   string
		mutate func(img []byte)
	}{
		{"data past the image", func(img []byte) { e := entry(img, 4); e[24], e[25], e[26] = 0xff, 0x3f, 0; e[27] = 1 }},
		{"data inside the table", func(img []byte) { e := entry(img, 4); e[24] = 64; e[27] = 1 }},
		{"empty with a wild offset", func(img []byte) { e := entry(img, 4); e[24], e[25], e[26] = 0xff, 0xff, 0xff }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info, err := sku.Parse(vendorImage(t, tt.mutate))
			if err != nil {
				t.Fatalf("Parse = %v, want the identity despite the bad entry", err)
			}
			if info.MAC2() != macDedicated {
				t.Errorf("MAC2 = %x", info.MAC2())
			}
		})
	}
}

func TestParseFailsWhenTheXMLEntryIsBad(t *testing.T) {
	img := vendorImage(t, func(img []byte) {
		e := img[sku.TableOffset:][:sku.EntrySize]
		e[24], e[25], e[26] = 0xff, 0x3f, 0
	})
	if _, err := sku.Parse(img); !errors.Is(err, sku.ErrEntry) {
		t.Fatalf("Parse = %v, want ErrEntry", err)
	}
}

func TestParseEmptyXMLEntryDoesNotPanic(t *testing.T) {
	img := vendorImage(t, func(img []byte) {
		e := img[sku.TableOffset:][:sku.EntrySize]
		e[24], e[25], e[26] = 0xff, 0xff, 0xff
		e[27], e[28], e[29] = 0, 0, 0
	})
	if _, err := sku.Parse(img); !errors.Is(err, sku.ErrXML) {
		t.Fatalf("Parse = %v, want ErrXML", err)
	}
}
