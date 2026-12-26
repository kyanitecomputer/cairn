// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package flashmap

import (
	"errors"
	"testing"

	"src.kyanite.computer/aspeed-go/hal/flash"
)

func TestTheBoardMapIsValid(t *testing.T) {
	if err := Check(Areas(), ChipSize, EraseSize); err != nil {
		t.Fatal(err)
	}
	s := Store()
	if s.End() != ChipSize || s.Base < FirmwareSize {
		t.Errorf("store %+v is not at the top, above the firmware", s)
	}
}

func TestCheck(t *testing.T) {
	fw := Area{"fstart", flash.Region{Base: 0, Size: FirmwareSize}}
	tests := []struct {
		name  string
		areas []Area
		want  error
	}{
		{"store inside the firmware", []Area{fw, {"store", flash.Region{Base: FirmwareSize - EraseSize, Size: 2 * EraseSize}}}, ErrFirmware},
		{"store first, firmware over it", []Area{{"store", flash.Region{Base: 0, Size: 4 * EraseSize}}, fw}, ErrFirmware},
		{"store one block into the firmware", []Area{fw, {"store", flash.Region{Base: ChipSize - StoreSize, Size: StoreSize}}, {"fstart", flash.Region{Base: ChipSize - 1<<10, Size: 1 << 10}}}, ErrFirmware},
		{"store past the chip", []Area{fw, {"store", flash.Region{Base: ChipSize - EraseSize, Size: 2 * EraseSize}}}, ErrLayout},
		{"store off the erase blocks", []Area{fw, {"store", flash.Region{Base: StoreBase + 4096, Size: StoreSize - 4096}}}, ErrLayout},
		{"empty store", []Area{fw, {"store", flash.Region{Base: StoreBase}}}, ErrLayout},
		{"negative base", []Area{fw, {"store", flash.Region{Base: -EraseSize, Size: 2 * EraseSize}}}, ErrLayout},
		{"just above the firmware", []Area{fw, {"store", flash.Region{Base: FirmwareSize, Size: 2 * EraseSize}}}, nil},
	}
	for _, tt := range tests {
		if err := Check(tt.areas, ChipSize, EraseSize); !errors.Is(err, tt.want) {
			t.Errorf("%s: error = %v, want %v", tt.name, err, tt.want)
		}
	}
}

func TestDescribe(t *testing.T) {
	got := Describe(Areas())
	want := []string{
		"fstart  0x0000000 - 0x1000000 (16384 KiB)",
		"store   0x3e00000 - 0x4000000 (2048 KiB)",
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("Describe = %q, want %q", got, want)
	}
}
