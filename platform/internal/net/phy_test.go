// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"strings"
	"testing"

	"src.kyanite.computer/aspeed-go/hal/an8801r"
	"src.kyanite.computer/aspeed-go/hal/rtl8211e"
)

func TestOpenPHY(t *testing.T) {
	const other = 0x00221622
	for _, tt := range []struct {
		name  string
		found []rtl8211e.Entry
		want  PHYInfo
		err   string
	}{
		{"nothing", nil, PHYInfo{}, "no PHY answers"},
		{"unknown", []rtl8211e.Entry{{Addr: 3, ID: other}}, PHYInfo{Addr: 3, ID: other}, ""},
		{"at the broadcast address and its own", []rtl8211e.Entry{{Addr: 0, ID: rtl8211e.PHYID}, {Addr: 1, ID: rtl8211e.PHYID}}, PHYInfo{Addr: 1, ID: rtl8211e.PHYID}, ""},
		{"at the broadcast address only", []rtl8211e.Entry{{Addr: 0, ID: an8801r.PHYID}}, PHYInfo{Addr: 0, ID: an8801r.PHYID}, ""},
		{"unknown, at the broadcast address and its own", []rtl8211e.Entry{{Addr: 0, ID: other}, {Addr: 4, ID: other}}, PHYInfo{Addr: 4, ID: other}, ""},
		{"known at the broadcast address, next to an unknown one", []rtl8211e.Entry{{Addr: 0, ID: rtl8211e.PHYID}, {Addr: 4, ID: other}}, PHYInfo{Addr: 0, ID: rtl8211e.PHYID}, ""},
		{"next to an unknown one", []rtl8211e.Entry{{Addr: 1, ID: other}, {Addr: 2, ID: an8801r.PHYID}}, PHYInfo{Addr: 2, ID: an8801r.PHYID}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			phy, info, err := openPHY(nil, tt.found)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Errorf("error %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil || info != tt.want {
				t.Fatalf("%+v, %v, want %+v", info, err, tt.want)
			}
			if _, isAiroha := phy.(*airoha); isAiroha != (info.ID == an8801r.PHYID) {
				t.Errorf("driver %T for %08x", phy, info.ID)
			}
			if d, ok := phy.(*rtl8211e.Device); ok && d.Generic != (info.ID == other) {
				t.Errorf("generic driver %t for %08x", d.Generic, info.ID)
			}
		})
	}
}

// airohaBus is the registers of an AN8801R with a link. It counts how often the
// mode of the RGMII side is set, through the window that starts with page 4.
type airohaBus struct {
	regs  map[uint16]uint16
	modes int
}

func (b *airohaBus) Read(_, _ uint8, reg uint16) (uint16, error) { return b.regs[reg], nil }

func (b *airohaBus) Write(_, _ uint8, reg, val uint16) error {
	b.regs[reg] = val
	if reg == 0x12 && val == 0x5054 {
		b.modes++
	}
	return nil
}

func TestAirohaFollowsTheSpeed(t *testing.T) {
	const bmsr, gbcr, gbsr, anar, anlpar = 1, 9, 10, 4, 5
	bus := &airohaBus{regs: map[uint16]uint16{bmsr: 1<<2 | 1<<5, gbcr: 1 << 9, gbsr: 1 << 11, anar: 1 << 8, anlpar: 1 << 8}}
	phy := &airoha{dev: an8801r.Device{MDIO: bus}}
	status := func(speed, modes int) {
		t.Helper()
		st, err := phy.Status()
		if err != nil || st.Up != (speed != 0) || st.Link.SpeedMbps != speed || bus.modes != modes {
			t.Errorf("status %+v, %v, mode set %d times, want %d Mbit/s and %d", st, err, bus.modes, speed, modes)
		}
	}
	status(1000, 1)
	status(1000, 1)
	bus.regs[bmsr] = 0
	status(0, 1)
	bus.regs[bmsr], bus.regs[gbsr] = 1<<2|1<<5, 0
	status(100, 2)
}
