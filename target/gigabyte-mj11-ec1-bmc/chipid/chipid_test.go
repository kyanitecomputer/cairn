// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package chipid

import "testing"

func TestMAC(t *testing.T) {
	tests := []struct {
		name      string
		low, high uint32
		ok        bool
	}{
		{"typical", 0x1234abcd, 0x00ef5678, true},
		{"low only", 1, 0, true},
		{"high only", 0, 1, true},
		{"all zeros", 0, 0, false},
		{"all ones", 0xffffffff, 0xffffffff, false},
		{"ones in the ID bits only", 0xffffffff, 0x0fffffff, false},
		{"zeros in the ID bits, ADC value set", 0, 0xf0000000, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mac, ok := MAC(tt.low, tt.high)
			if ok != tt.ok {
				t.Fatalf("ok = %v, want %v", ok, tt.ok)
			}
			if !ok {
				return
			}
			if mac[0]&0x01 != 0 || mac[0]&0x02 == 0 {
				t.Errorf("%x is not unicast and locally administered", mac)
			}
			if mac == [6]byte{} {
				t.Error("zero address")
			}
			if again, _ := MAC(tt.low, tt.high); again != mac {
				t.Errorf("not stable: %x then %x", mac, again)
			}
		})
	}
}

func TestMACIgnoresTheADCValue(t *testing.T) {
	a, _ := MAC(0x1234abcd, 0x00ef5678)
	b, _ := MAC(0x1234abcd, 0xa0ef5678)
	if a != b {
		t.Errorf("bits 63:60 are not part of the ID: %x differs from %x", a, b)
	}
}

func TestMACDiffersBetweenChips(t *testing.T) {
	seen := map[[6]byte][2]uint32{}
	for low := uint32(1); low <= 2000; low++ {
		for _, high := range []uint32{0, 1, 0x00ef5678} {
			mac, _ := MAC(low, high)
			if prev, dup := seen[mac]; dup {
				t.Fatalf("IDs %x and %x give %x", prev, [2]uint32{low, high}, mac)
			}
			seen[mac] = [2]uint32{low, high}
		}
	}
}
