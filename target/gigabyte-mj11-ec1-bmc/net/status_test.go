// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/aspeed-go/hal/rtl8211e"
)

func TestStatusFormat(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	mac := [6]byte{0x02, 0, 0, 0, 0, 2}
	phy := PHYInfo{Addr: 1, ID: rtl8211e.PHYID}
	lease := AddrState{
		Source: SourceDHCP, Prefix: netip.MustParsePrefix("10.20.30.40/24"),
		Gateway: netip.MustParseAddr("10.20.30.1"), DNS: []netip.Addr{netip.MustParseAddr("10.20.0.53"), netip.MustParseAddr("10.20.0.54")},
		Since: now.Add(-90 * time.Second),
	}
	tests := []struct {
		name string
		st   Status
		want []string
		not  []string
	}{
		{
			name: "no PHY",
			st: Status{
				MAC: mac, Now: now, Addr: AddrState{Source: SourceNone},
				Link: LinkState{Err: "find phy: no PHY answers on the MDIO bus"},
			},
			want: []string{"Link:      down: find phy: no PHY answers on the MDIO bus", "PHY:       not found", "02:00:00:00:00:02", "Address:   none", "MAC not started"},
		},
		{
			name: "cable but no partner",
			st:   Status{MAC: mac, Now: now, Link: LinkState{PHYFound: true, PHY: phy}, Addr: AddrState{Source: SourceNone}},
			want: []string{"down (no carrier or negotiation running)", "RTL8211E at MDIO address 1 (id 001cc915)"},
		},
		{
			name: "up with a lease",
			st: Status{
				MAC: mac, Now: now, MACRunning: true,
				Link:   LinkState{PHYFound: true, PHY: phy, Up: true, Link: Link{SpeedMbps: 1000, FullDuplex: true}, Since: now.Add(-time.Minute), Changes: 1},
				Addr:   lease,
				Frames: ftgmac100.Stats{TxFrames: 3, TxBytes: 300, RxFrames: 5, RxBytes: 700, RxErrors: 4, RxCRC: 3, RxRXErr: 1, RxRunt: 2, RxFIFOFull: 1},
			},
			want: []string{
				"up, 1000 Mbit/s full duplex, for 1m0s, 1 changes",
				"10.20.30.40/24 (dhcp, for 1m30s)", "Gateway:   10.20.30.1", "DNS:       10.20.0.53, 10.20.0.54",
				"TX:        3 frames, 300 bytes", "RX:        5 frames, 700 bytes, 4 bad",
				"RX bad:    crc 3, rx error 1, too long 0, runt 2, odd nibble 0; fifo full 1",
			},
			not: []string{"MAC not started"},
		},
		{
			name: "static fallback after DHCP failed",
			st: Status{
				MAC: mac, Now: now,
				Link: LinkState{PHYFound: true, PHY: phy, Up: true, Link: Link{SpeedMbps: 100}, Since: now},
				Addr: AddrState{Source: SourceStatic, Prefix: netip.MustParsePrefix("192.168.0.2/24"), Since: now, Attempts: 4, Failed: true},
			},
			want: []string{"100 Mbit/s half duplex", "192.168.0.2/24 (static", "DHCP:      no lease after 4 attempts, still trying"},
			not:  []string{"Gateway:", "RX bad:"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.st.Format()
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("output lacks %q:\n%s", w, got)
				}
			}
			for _, n := range tt.not {
				if strings.Contains(got, n) {
					t.Errorf("output has %q:\n%s", n, got)
				}
			}
		})
	}
}
