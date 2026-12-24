// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package flashstore

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"src.kyanite.computer/core/ramnor"
	"src.kyanite.computer/scree"
	"src.kyanite.computer/scree/blkdev"
	"src.kyanite.computer/scree/driver"
)

var errRead = errors.New("test read error")

// chip is a flash chip with this ID.
type chip [3]byte

func (c chip) ReadID() [3]byte { return c }

var present = chip{0xc2, 0x25, 0x3a}

// deadBus reads as blank until its chip is asked for the ID, which brings the
// bus back.
type deadBus struct {
	blkdev.BlockDevice
	back bool
}

func (d *deadBus) ReadAt(block, off int, dst []byte) error {
	if !d.back {
		for i := range dst {
			dst[i] = 0xff
		}
		return nil
	}
	return d.BlockDevice.ReadAt(block, off, dst)
}

func (d *deadBus) ReadID() [3]byte {
	d.back = true
	return present
}

// unreadable fails every read of its first superblock.
type unreadable struct{ blkdev.BlockDevice }

func (d unreadable) ReadAt(block, off int, dst []byte) error {
	if block == 0 {
		return errRead
	}
	return d.BlockDevice.ReadAt(block, off, dst)
}

func TestMountOrFormatBlank(t *testing.T) {
	tests := []struct {
		name      string
		prepare   func(t *testing.T, dev blkdev.BlockDevice)
		wrap      func(blkdev.BlockDevice) blkdev.BlockDevice
		wantErr   error // nil means a volume is there afterwards
		wantKept  bool  // the device must be left as it was
		wantEntry bool  // the volume must still hold its namespace
	}{
		{name: "blank flash is formatted"},
		{name: "volume with data is kept", prepare: func(t *testing.T, dev blkdev.BlockDevice) {
			if err := Format(dev); err != nil {
				t.Fatalf("Format() error = %v", err)
			}
			st, err := scree.Mount(dev, scree.MountOptions{})
			if err != nil {
				t.Fatalf("Mount() error = %v", err)
			}
			if _, err := st.CreateNamespace("kept"); err != nil {
				t.Fatalf("CreateNamespace() error = %v", err)
			}
		}, wantKept: true, wantEntry: true},
		{name: "torn superblocks are not formatted", prepare: func(t *testing.T, dev blkdev.BlockDevice) {
			if err := Format(dev); err != nil {
				t.Fatalf("Format() error = %v", err)
			}
			for block := range 2 {
				if err := dev.EraseBlock(block); err != nil {
					t.Fatalf("EraseBlock(%d) error = %v", block, err)
				}
				torn := bytes.Repeat([]byte{0xff}, dev.WriteSize())
				copy(torn, "SCREE\x00\x01\x00junk")
				if err := dev.WriteAt(block, 0, torn); err != nil {
					t.Fatalf("WriteAt(%d) error = %v", block, err)
				}
			}
		}, wantErr: scree.ErrCorrupt, wantKept: true},
		{name: "read error is not formatted", prepare: func(t *testing.T, dev blkdev.BlockDevice) {
			if err := Format(dev); err != nil {
				t.Fatalf("Format() error = %v", err)
			}
			if err := dev.EraseBlock(1); err != nil {
				t.Fatalf("EraseBlock() error = %v", err)
			}
		}, wrap: func(dev blkdev.BlockDevice) blkdev.BlockDevice { return unreadable{dev} }, wantErr: errRead, wantKept: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flash, err := ramnor.New(driver.Geometry{TotalSize: 16 * 4096, EraseBlockSize: 4096, PageSize: 256, EraseValue: 0xff})
			if err != nil {
				t.Fatalf("ramnor.New() error = %v", err)
			}
			dev, err := blkdev.NewNOR(flash)
			if err != nil {
				t.Fatalf("NewNOR() error = %v", err)
			}
			if tt.prepare != nil {
				tt.prepare(t, dev)
			}
			before := readAll(t, flash)
			var used blkdev.BlockDevice = dev
			if tt.wrap != nil {
				used = tt.wrap(dev)
			}

			formatted, err := MountOrFormatBlank("test", used, present, "a console command")
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("MountOrFormatBlank() error = %v, want %v", err, tt.wantErr)
			}
			if formatted != (tt.name == "blank flash is formatted") {
				t.Fatalf("MountOrFormatBlank() formatted = %v", formatted)
			}
			if tt.wantKept && !bytes.Equal(readAll(t, flash), before) {
				t.Fatal("MountOrFormatBlank() changed a device it did not format")
			}
			if tt.wantErr != nil {
				return
			}
			st, err := scree.Mount(dev, scree.MountOptions{})
			if err != nil {
				t.Fatalf("Mount() after mountOrFormatBlank error = %v", err)
			}
			if _, ok, _ := st.LookupNamespace("kept"); ok != tt.wantEntry {
				t.Fatalf("namespace kept present = %v, want %v", ok, tt.wantEntry)
			}
		})
	}
}

func TestDeadBusIsNotFormatted(t *testing.T) {
	flash, err := ramnor.New(driver.Geometry{TotalSize: 16 * 4096, EraseBlockSize: 4096, PageSize: 256, EraseValue: 0xff})
	if err != nil {
		t.Fatal(err)
	}
	dev, err := blkdev.NewNOR(flash)
	if err != nil {
		t.Fatal(err)
	}
	if err := Format(dev); err != nil {
		t.Fatal(err)
	}
	before := readAll(t, flash)
	for _, id := range []chip{{}, {0xff, 0xff, 0xff}} {
		if formatted, err := MountOrFormatBlank("test", &deadBus{BlockDevice: dev}, id, ""); formatted || !errors.Is(err, ErrNoChip) {
			t.Errorf("MountOrFormatBlank() with ID %x = %v, %v, want %v", id, formatted, err, ErrNoChip)
		}
	}
	bus := &deadBus{BlockDevice: dev}
	if formatted, err := MountOrFormatBlank("test", bus, bus, ""); formatted || err != nil {
		t.Errorf("MountOrFormatBlank() on a bus that comes back = %v, %v, want a mounted volume", formatted, err)
	}
	if !bytes.Equal(readAll(t, flash), before) {
		t.Error("the volume was changed")
	}
}

// flaky fails its first reads.
type flaky struct {
	blkdev.BlockDevice
	failures, reads int
}

func (d *flaky) ReadAt(_, _ int, dst []byte) error {
	d.reads++
	if d.reads <= d.failures {
		return errRead
	}
	dst[0] = 1
	return nil
}

func TestRetryReads(t *testing.T) {
	tests := []struct {
		failures, wantReads int
		wantErr             error
	}{
		{0, 1, nil},
		{readTries - 1, readTries, nil},
		{readTries, readTries, errRead},
	}
	for _, tt := range tests {
		dev, dst := &flaky{failures: tt.failures}, make([]byte, 1)
		err := RetryReads(dev).ReadAt(0, 0, dst)
		if !errors.Is(err, tt.wantErr) || dev.reads != tt.wantReads || (err == nil) != (dst[0] == 1) {
			t.Errorf("%d failures: error %v after %d reads, want %v after %d", tt.failures, err, dev.reads, tt.wantErr, tt.wantReads)
		}
	}
}

func readAll(t *testing.T, flash *ramnor.Flash) []byte {
	t.Helper()
	buf := make([]byte, flash.Geometry().TotalSize)
	if _, err := flash.ReadAt(buf, 0); err != nil {
		t.Fatalf("ReadAt() error = %v", err)
	}
	return buf
}

// TestDamageIsReported damages records of a volume: the log of the mount and the
// report of the console must tell.
func TestDamageIsReported(t *testing.T) {
	const unit = 256
	tests := []struct {
		name    string
		damage  []int // records from the end of the journal, 0 is the last
		wantLog string
		want    string
	}{
		{"none", nil, "level=INFO msg=\"store: mounted existing Scree volume\" volume=test damaged_records=0 torn_record=false", "Mount:      no damaged records\n"},
		{"last", []int{0}, "level=INFO msg=\"store: mounted existing Scree volume\" volume=test damaged_records=0 torn_record=true", "Mount:      no damaged records; the last write was cut short\n"},
		{"middle", []int{2}, "level=ERROR msg=\"store: mounted existing Scree volume\" volume=test damaged_records=1 torn_record=false", "Mount:      DAMAGED RECORDS: 1, their changes are lost\n"},
		{"both", []int{0, 2}, "level=ERROR msg=\"store: mounted existing Scree volume\" volume=test damaged_records=1 torn_record=true", "their changes are lost; the last write was cut short\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flash, err := ramnor.New(driver.Geometry{TotalSize: 16 * 4096, EraseBlockSize: 4096, PageSize: unit, EraseValue: 0xff})
			if err != nil {
				t.Fatal(err)
			}
			dev, err := blkdev.NewNOR(flash)
			if err != nil {
				t.Fatal(err)
			}
			if err := Format(dev); err != nil {
				t.Fatal(err)
			}
			st, err := scree.Mount(dev, scree.MountOptions{})
			if err != nil {
				t.Fatal(err)
			}
			ns, err := st.CreateNamespace("test")
			if err != nil {
				t.Fatal(err)
			}
			for i := range 5 {
				if err := st.PutMeta(ns, "key", []byte{byte(i)}); err != nil {
					t.Fatal(err)
				}
			}
			const journal = 4 * 4096 // after the super and master blocks
			last := journal + (st.Stats().JournalUsedUnits-1)*unit
			for _, n := range tt.damage {
				if _, err := flash.WriteAt(make([]byte, unit), int64(last-n*unit)); err != nil {
					t.Fatal(err)
				}
			}

			var log strings.Builder
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			t.Cleanup(func() { slog.SetDefault(old) })
			if _, err := MountOrFormatBlank("test", dev, present, ""); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(log.String(), tt.wantLog) {
				t.Errorf("log lacks %q:\n%s", tt.wantLog, &log)
			}
			st, err = scree.Mount(dev, scree.MountOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got := Report(st.Stats()); !strings.Contains(got, tt.want) {
				t.Errorf("Report() lacks %q:\n%s", tt.want, got)
			}
		})
	}
}
