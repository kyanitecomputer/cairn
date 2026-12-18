// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package flashstore

import (
	"bytes"
	"errors"
	"testing"

	"src.kyanite.computer/core/ramnor"
	"src.kyanite.computer/scree"
	"src.kyanite.computer/scree/blkdev"
	"src.kyanite.computer/scree/driver"
)

var errRead = errors.New("test read error")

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

			formatted, err := MountOrFormatBlank("test", used, "a console command")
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

func readAll(t *testing.T, flash *ramnor.Flash) []byte {
	t.Helper()
	buf := make([]byte, flash.Geometry().TotalSize)
	if _, err := flash.ReadAt(buf, 0); err != nil {
		t.Fatalf("ReadAt() error = %v", err)
	}
	return buf
}
