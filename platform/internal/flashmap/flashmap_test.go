// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package flashmap

import (
	"errors"
	"testing"

	"src.kyanite.computer/aspeed-go/hal/flash"
)

var board = Map{Chip: 64 << 20, Firmware: 16 << 20, Store: 2 << 20}

func TestMap(t *testing.T) {
	if err := Check(board.Areas(), board.Chip, EraseSize); err != nil {
		t.Fatal(err)
	}
	if s := board.Region(); s.End() != board.Chip || s.Size != board.Store {
		t.Errorf("store %+v is not at the top", s)
	}
}

func TestMapWithAStoreElsewhere(t *testing.T) {
	m := Map{Chip: 64 << 20, Firmware: 58 << 20, Store: 2 << 20, Offset: 58 << 20, Erase: 4 << 10}
	if err := Check(m.Areas(), m.Chip, int64(m.EraseUnit())); err != nil {
		t.Fatal(err)
	}
	if got, want := m.Region(), (flash.Region{Base: 58 << 20, Size: 2 << 20}); got != want {
		t.Errorf("store %+v, want %+v", got, want)
	}
	if m.EraseUnit() != 4<<10 || board.EraseUnit() != EraseSize {
		t.Errorf("erase units %d and %d", m.EraseUnit(), board.EraseUnit())
	}
}

func TestCheck(t *testing.T) {
	fw := Area{"firmware", flash.Region{Base: 0, Size: board.Firmware}}
	tests := []struct {
		name  string
		areas []Area
		want  error
	}{
		{"store inside the firmware", []Area{fw, {"store", flash.Region{Base: board.Firmware - EraseSize, Size: 2 * EraseSize}}}, ErrFirmware},
		{"store first, firmware over it", []Area{{"store", flash.Region{Base: 0, Size: 4 * EraseSize}}, fw}, ErrFirmware},
		{"store one block into the firmware", []Area{fw, {"store", flash.Region{Base: board.Chip - board.Store, Size: board.Store}}, {"firmware", flash.Region{Base: board.Chip - 1<<10, Size: 1 << 10}}}, ErrFirmware},
		{"store past the chip", []Area{fw, {"store", flash.Region{Base: board.Chip - EraseSize, Size: 2 * EraseSize}}}, ErrLayout},
		{"store off the erase blocks", []Area{fw, {"store", flash.Region{Base: board.Region().Base + 4096, Size: board.Store - 4096}}}, ErrLayout},
		{"empty store", []Area{fw, {"store", flash.Region{Base: board.Region().Base}}}, ErrLayout},
		{"negative base", []Area{fw, {"store", flash.Region{Base: -EraseSize, Size: 2 * EraseSize}}}, ErrLayout},
		{"just above the firmware", []Area{fw, {"store", flash.Region{Base: board.Firmware, Size: 2 * EraseSize}}}, nil},
	}
	for _, tt := range tests {
		if err := Check(tt.areas, board.Chip, EraseSize); !errors.Is(err, tt.want) {
			t.Errorf("%s: error = %v, want %v", tt.name, err, tt.want)
		}
	}
}

func TestDescribe(t *testing.T) {
	got := Describe(board.Areas())
	want := []string{
		"firmware 0x0000000 - 0x1000000 (16384 KiB)",
		"store    0x3e00000 - 0x4000000 (2048 KiB)",
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("Describe = %q, want %q", got, want)
	}
}
