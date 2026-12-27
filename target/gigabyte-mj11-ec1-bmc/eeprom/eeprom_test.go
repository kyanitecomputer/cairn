// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package eeprom_test

import (
	"bytes"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"src.kyanite.computer/cairn/pkg/fru"
	"src.kyanite.computer/cairn/pkg/fru/frutest"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/eeprom"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku/skutest"
)

// wrapping is an EEPROM whose address wraps at len(data), as a 24Cxx's does,
// seen through the 64 KiB a 16-bit address reaches.
type wrapping struct {
	data []byte
	err  error
	// reads counts the reads, to show the report stays on the read path.
	reads int
}

func (w *wrapping) ReadAt(p []byte, off int64) (int, error) {
	w.reads++
	if w.err != nil {
		return 0, w.err
	}
	if off < 0 || off+int64(len(p)) > eeprom.MaxSize {
		return 0, io.EOF
	}
	for i := range p {
		p[i] = w.data[(int(off)+i)%len(w.data)]
	}
	return len(p), nil
}

const (
	secretSerial = "SYNTHSN-0042"
	secretAsset  = "ASSET-TAG-77"
	secretCustom = "CUSTOM-SECRET"
)

func boardFRU() []byte {
	return frutest.Info(fru.Board, 25, 15*24*60,
		frutest.Text("GIGABYTE"), frutest.Text("MJ11-EC1-OT"), frutest.Text(secretSerial),
		frutest.Text("123456789AB"), frutest.Text("FILE-ID-X"), frutest.Text(secretCustom))
}

func productFRU() []byte {
	return frutest.Info(fru.Product, 25, 0,
		frutest.Text("GIGABYTE"), frutest.ASCII6("G431-MM0-OT"), frutest.BCD("000000000001"),
		frutest.BCD("0100"), frutest.Text(secretSerial), frutest.Text(secretAsset), frutest.Empty)
}

func chassisFRU() []byte {
	return frutest.Info(fru.Chassis, 17, 0, frutest.Text("01234567"), frutest.Text(secretSerial))
}

// image builds an EEPROM of size bytes: the SKU image, a full FRU at 0x4000, a
// board-only FRU with multirecords at 0x4400, and nothing at 0x4800.
func image(size int) []byte {
	img := skutest.Image(skutest.XML(skutest.DedicatedMAC, skutest.SharedMAC), size)
	put := func(off int, b []byte) {
		if off+len(b) <= size {
			copy(img[off:], b)
		}
	}
	put(0x4000, frutest.Image(1024, frutest.Layout{Chassis: 8, Board: 40, Product: 120},
		nil, chassisFRU(), boardFRU(), productFRU(), nil))
	put(0x4400, frutest.Image(1024, frutest.Layout{Board: 8, Multi: 200}, nil, nil, boardFRU(), nil,
		append(frutest.Record(0x03, false, []byte{1, 2}), frutest.Record(0xc0, true, []byte(secretCustom))...)))
	return img
}

func report(r io.ReaderAt) string {
	var b strings.Builder
	eeprom.Report(&b, r)
	return b.String()
}

func TestProbe(t *testing.T) {
	tests := []struct {
		name string
		r    io.ReaderAt
		kind eeprom.SizeKind
		size int
	}{
		{"24C32", &wrapping{data: image(4096)}, eeprom.SizeExact, 4096},
		{"24C64", &wrapping{data: image(8192)}, eeprom.SizeExact, 8192},
		{"24C128", &wrapping{data: image(16384)}, eeprom.SizeExact, 16384},
		{"24C256", &wrapping{data: image(32768)}, eeprom.SizeExact, 32768},
		{"24C512", &wrapping{data: image(65536)}, eeprom.SizeAtLeast, 65536},
		{"blank", &wrapping{data: bytes.Repeat([]byte{0xff}, 32768)}, eeprom.SizeUnknown, 0},
		{"zeroed", &wrapping{data: make([]byte, 32768)}, eeprom.SizeUnknown, 0},
		{"bus error", &wrapping{data: image(4096), err: errors.New("i2c: not acknowledged")}, eeprom.SizeUnknown, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := eeprom.Probe(tc.r)
			if got.Kind != tc.kind || got.Bytes != tc.size {
				t.Errorf("Probe = %+v, want kind %d size %d", got, tc.kind, tc.size)
			}
			if tc.kind == eeprom.SizeUnknown && got.Reason == "" {
				t.Error("unknown size without a reason")
			}
		})
	}
}

func TestProbeShortReader(t *testing.T) {
	r := io.NewSectionReader(bytes.NewReader(image(32768)), 0, 5000)
	if got := eeprom.Probe(r); got.Kind != eeprom.SizeUnknown {
		t.Errorf("Probe = %+v on a reader that ends at 5000", got)
	}
}

func TestReport(t *testing.T) {
	out := report(&wrapping{data: image(32768)})
	for _, want := range []string{
		"size:   32768 bytes (the address wraps at 0x8000)",
		"SKU     @0x0000: header magic ok, length ",
		`entry "sku.xml.gz": offset 0x100, `,
		`NIC policy "Failover1"`,
		"Interface1 (Dedicated): 02:4b:59:00:00:01",
		"Interface2 (Shared): 02:4b:59:00:00:02",
		"FRU     @0x4000: IPMI FRU, common header ok",
		"chassis      @0x8, 32 bytes: checksum ok",
		"type 0x11",
		`part number "01234567"`,
		"serial number <12 bytes>",
		"board        @0x28, ",
		`manufacturer "GIGABYTE"`,
		`product name "MJ11-EC1-OT"`,
		`part number "123456789AB"`,
		"manufactured 1996-01-16",
		"custom <13 bytes>",
		"product      @0x78, ",
		`product name "G431-MM0-OT "`,
		`part number "000000000001"`,
		"asset tag <12 bytes>",
		"FRU     @0x4400: IPMI FRU, common header ok",
		"2 records",
		"type 0x03 (management access), 2 bytes, data checksum ok",
		"type 0xc0 (OEM), 13 bytes, data checksum ok",
		"FRU     @0x4800: not an IPMI FRU (erased, all 0xff)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q", want)
		}
	}
	if t.Failed() {
		t.Logf("report:\n%s", out)
	}
}

func TestReportHidesSecrets(t *testing.T) {
	out := report(&wrapping{data: image(32768)})
	for _, secret := range []string{secretSerial, secretAsset, secretCustom, "FILE-ID-X", "SYNTHSN", "ASSET", "CUSTOM"} {
		if strings.Contains(out, secret) {
			t.Errorf("report shows %q:\n%s", secret, out)
		}
	}
	// no hex dump either: no run of hex pairs but the MACs
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "Interface") {
			continue
		}
		if strings.Count(line, ":") > 3 && !strings.HasPrefix(strings.TrimSpace(line), "FRU") {
			t.Errorf("line looks like a dump: %q", line)
		}
	}
}

func TestReportSmallEEPROM(t *testing.T) {
	out := report(&wrapping{data: image(4096)})
	for _, want := range []string{
		"size:   4096 bytes",
		"FRU     @0x4000: beyond the end of the EEPROM",
		"FRU     @0x4800: beyond the end of the EEPROM",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
}

func TestReportBrokenSKUHeader(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(img []byte)
		want   string
	}{
		{"magic", func(img []byte) { img[0] = 'g'; fixSum(img) }, "magic BAD, length 501 (ok), byte sum ok"},
		{"length", func(img []byte) { img[9], img[10], img[11] = 1, 0, 0; fixSum(img) }, "magic ok, length 1 (BAD), byte sum ok"},
		{"sum", func(img []byte) { img[15]++ }, "magic ok, length 501 (ok), byte sum BAD"},
		{"erased", func(img []byte) { copy(img[:16], bytes.Repeat([]byte{0xff}, 16)) }, "byte sum BAD"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			img := image(32768)
			tc.mutate(img)
			out := report(&wrapping{data: img})
			if !strings.Contains(out, tc.want) {
				t.Errorf("report lacks %q:\n%s", tc.want, out)
			}
			if strings.Contains(out, "entry ") {
				t.Errorf("entries listed for a bad header:\n%s", out)
			}
		})
	}
}

func fixSum(img []byte) {
	var s int
	for _, b := range img[:14] {
		s += int(b)
	}
	img[14], img[15] = byte(s), byte(s>>8)
}

func TestReportSKUContentProblems(t *testing.T) {
	img := skutest.Build(32768,
		skutest.Part{Name: "weird\x1b[31mname", Data: []byte("x")},
		skutest.Part{Name: sku.XMLEntry, Data: skutest.Gzip(skutest.XML("00:00:00:00:00:00", ""))})
	out := report(&wrapping{data: img})
	for _, want := range []string{`entry "weird?[31mname"`, "Interface1 (Dedicated): unusable MAC", "Interface2 (Shared): no MAC"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if strings.ContainsRune(out, 0x1b) {
		t.Error("escape character in the report")
	}
}

func TestReportFRUProblems(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(img []byte)
		want   string
	}{
		{"header checksum", func(img []byte) { img[0x4007]++ }, "FRU     @0x4000: not an IPMI FRU (fru: bad header checksum)"},
		{"version", func(img []byte) { img[0x4000] = 2 }, "not an IPMI FRU (fru: unsupported format version)"},
		{"all zero", func(img []byte) { clear(img[0x4000:0x4400]) }, "FRU     @0x4000: not an IPMI FRU (all zero)"},
		{"area checksum", func(img []byte) { img[0x4000+40+7]++ }, "board        @0x28, 80 bytes: checksum BAD"},
		{"record checksum", func(img []byte) { img[0x4400+200+5]++ }, "type 0x03 (management access), 2 bytes, data checksum BAD"},
		{"first record header", func(img []byte) { img[0x4400+200+4]++ }, "multirecord  @0xc8, 824 bytes: unusable (fru: bad header checksum: record 0)"},
		{"second record header", func(img []byte) { img[0x4400+207+4]++ }, "stopped: fru: bad header checksum: record 1"},
		{"area offset outside the window", func(img []byte) {
			img[0x4003] = 255
			var sum byte
			for _, b := range img[0x4000:0x4007] {
				sum += b
			}
			img[0x4007] = -sum
		}, "board        @0x7f8, 0 bytes: unusable (fru: area outside the image"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			img := image(32768)
			tc.mutate(img)
			out := report(&wrapping{data: img})
			if !strings.Contains(out, tc.want) {
				t.Errorf("report lacks %q:\n%s", tc.want, out)
			}
		})
	}
}

func TestReportReadErrors(t *testing.T) {
	out := report(&wrapping{data: image(32768), err: errors.New("i2c: timeout")})
	for _, want := range []string{"size:   unknown", "SKU     @0x0000: unreadable", "FRU     @0x4000: unreadable"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
}

func TestReportIsReadOnly(t *testing.T) {
	var _ io.ReaderAt = (*wrapping)(nil)
	r := &wrapping{data: image(32768)}
	_ = report(r)
	if r.reads == 0 {
		t.Error("report did not read")
	}
}

// TestReportListsEveryEntry mirrors a unit seen on silicon: a table with an
// entry of no data and, in another image, one that does not fit. The report
// lists them all and still decodes the NIC section.
func TestReportListsEveryEntry(t *testing.T) {
	xml := skutest.Gzip(skutest.XML(skutest.DedicatedMAC, skutest.SharedMAC))
	tests := []struct {
		name   string
		mutate func(img []byte)
		want   []string
	}{
		{"empty entry", nil, []string{
			`entry "sku.xml.gz": offset 0x`, `entry "other.bin": offset 0x`,
			`entry "NVRAM_MAC00.dat": empty (no data), skipped`, "Interface1 (Dedicated): " + skutest.DedicatedMAC,
		}},
		{"entry that does not fit", func(img []byte) {
			e := img[sku.TableOffset+2*sku.EntrySize:][:sku.EntrySize]
			e[24], e[25], e[26], e[27] = 0xff, 0x3f, 0, 1
		}, []string{
			`entry "other.bin": offset 0x`, `entry "NVRAM_MAC00.dat": offset 0x3fff, 1 bytes: BAD, does not fit the image`,
			"Interface1 (Dedicated): " + skutest.DedicatedMAC,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			img := skutest.Build(1664,
				skutest.Part{Name: sku.XMLEntry, Data: xml},
				skutest.Part{Name: "other.bin", Data: []byte("data")},
				skutest.Part{Name: "NVRAM_MAC00.dat"},
			)
			if tt.mutate != nil {
				tt.mutate(img)
			}
			full := make([]byte, 32768)
			copy(full, img)
			out := report(&wrapping{data: full})
			for _, w := range tt.want {
				if !strings.Contains(out, w) {
					t.Errorf("report lacks %q:\n%s", w, out)
				}
			}
		})
	}
}

func TestIdentity(t *testing.T) {
	onlyShared := image(1 << 15)
	copy(onlyShared, skutest.Image(skutest.XML("", skutest.SharedMAC), 4096))
	broken := image(1 << 15)
	broken[0] ^= 0xff
	for name, tt := range map[string]struct {
		r            io.ReaderAt
		mac, shared  string
		serial       string
		unique, fail bool
	}{
		"whole":                {&wrapping{data: image(1 << 15)}, skutest.DedicatedMAC, skutest.SharedMAC, secretSerial, true, false},
		"only the shared port": {&wrapping{data: onlyShared}, "00:00:00:00:00:00", skutest.SharedMAC, secretSerial, false, false},
		"no SKU image":         {&wrapping{data: broken}, "00:00:00:00:00:00", "00:00:00:00:00:00", secretSerial, false, true},
		"no EEPROM":            {&wrapping{err: errors.New("no bus")}, "00:00:00:00:00:00", "00:00:00:00:00:00", "", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			f, err := eeprom.New(tt.r).Read()
			if mac, shared := net.HardwareAddr(f.MAC[:]).String(), net.HardwareAddr(f.SharedMAC[:]).String(); mac != tt.mac || shared != tt.shared {
				t.Errorf("addresses %s and %s, want %s and %s", mac, shared, tt.mac, tt.shared)
			}
			if f.SerialNumber != tt.serial || (f.Unique != "") != tt.unique || (err != nil) != tt.fail {
				t.Errorf("facts %+v, %v", f, err)
			}
		})
	}
}
