// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/aspeed-go/hal/rtl8211e"
	"src.kyanite.computer/dmtf/ncsi"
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
			not:  []string{"Gateway:", "RX bad:", "Shared:"},
		},
		{
			name: "mode and the shared port with its NIC",
			st: Status{
				Mode: ModeFailover, Active: PortShared, MAC: mac, Now: now,
				Shared: &SharedStatus{
					Port: "MAC1", MAC: mac, MACRunning: true,
					Link: LinkState{Up: true, Link: Link{SpeedMbps: 1000, FullDuplex: true}, Since: now.Add(-5 * time.Second)},
					Sideband: SidebandStatus{
						Status: ncsi.Status{State: ncsi.StateActive, HaveChannel: true},
						Channels: []ncsi.ChannelInfo{{
							Active: true, HaveVersion: true,
							Version: ncsi.VersionID{NCSIVersion: [5]byte{0xf1, 0xf2, 0xf0}, PCIVendorID: 0x8086, PCIDeviceID: 0x1533, ManufacturerID: 343},
						}},
					},
					Frames: ftgmac100.Stats{TxFrames: 7, RxFrames: 9},
				},
			},
			want: []string{
				"Mode:      failover, the management address is on the shared port",
				"Shared:    up, 1000 Mbit/s full duplex on NC-SI package 0 channel 0, for 5s",
				"NIC:       NC-SI 1.2.0", "PCI 8086:1533", "(MAC1, RMII, NC-SI)", "TX:        7 frames",
			},
		},
		{
			name: "shared port waiting for the NIC",
			st:   Status{Shared: &SharedStatus{Port: "MAC1", Sideband: SidebandStatus{Status: ncsi.Status{State: ncsi.StateWaiting, Err: errors.New("no network controller answered")}}}},
			want: []string{"Shared:    down (NC-SI waiting: no network controller answered)", "MAC1 not started"},
		},
		{
			name: "shared port enabled without link",
			st:   Status{Shared: &SharedStatus{MACRunning: true, Sideband: SidebandStatus{Status: ncsi.Status{State: ncsi.StateActive}}}},
			want: []string{"Shared:    down (NC-SI package 0 channel 0 is enabled, the NIC port has no link)\n"},
		},
		{
			name: "shared, active, the link went away",
			st: Status{Now: now, Shared: &SharedStatus{
				Link:     LinkState{Since: now.Add(-time.Minute), Changes: 4},
				Sideband: SidebandStatus{Status: ncsi.Status{State: ncsi.StateActive}},
			}},
			want: []string{"the NIC port has no link), for 1m0s, 4 changes\n"},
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

func TestStatusFormatLease(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	st := AddrState{
		Source: SourceDHCP, Prefix: netip.MustParsePrefix("10.20.30.40/24"),
		Server: netip.MustParseAddr("10.20.30.2"), LeaseTime: 10 * time.Minute,
	}
	tests := []struct {
		name   string
		age    time.Duration
		change func(*AddrState)
		want   string
	}{
		{"new", 2 * time.Minute, func(*AddrState) {}, "Lease:     10m0s from 10.20.30.2, ends in 8m0s, renewed 0 times\n"},
		{"renewed", 4 * time.Minute, func(a *AddrState) { a.Renewals = 3 }, "Lease:     10m0s from 10.20.30.2, ends in 6m0s, renewed 3 times, last 4m0s ago\n"},
		{"ended", 11 * time.Minute, func(*AddrState) {}, "Lease:     10m0s from 10.20.30.2, ENDED 1m0s ago, renewed 0 times\n"},
		{"infinite", time.Hour, func(a *AddrState) { a.LeaseTime = 0 }, "Lease:     without end from 10.20.30.2, renewed 0 times\n"},
		{"failing", 6 * time.Minute, func(a *AddrState) { a.Failed = true }, "DHCP:      the lease is not renewed yet, still trying\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := st
			a.Leased = now.Add(-tt.age)
			tt.change(&a)
			if got := (Status{Now: now, Addr: a}).Format(); !strings.Contains(got, tt.want) {
				t.Errorf("status lacks %q:\n%s", tt.want, got)
			}
		})
	}
	static := Status{Now: now, Addr: AddrState{Source: SourceStatic, Prefix: st.Prefix}}
	if got := static.Format(); strings.Contains(got, "Lease:") {
		t.Errorf("status of a static address:\n%s", got)
	}
}

func TestStatusFormatAddressBeforePorts(t *testing.T) {
	st := Status{
		Mode: ModeShared, Active: PortShared, Port: "MAC2", Now: time.Now(),
		Addr:   AddrState{Source: SourceDHCP, Prefix: netip.MustParsePrefix("10.20.30.40/24"), Gateway: netip.MustParseAddr("10.20.30.1")},
		Shared: &SharedStatus{},
	}
	got := st.Format()
	addr, dedicated, shared := strings.Index(got, "Address:"), strings.Index(got, "MAC2"), strings.Index(got, "Shared:")
	if addr < 0 || addr > dedicated || addr > shared {
		t.Errorf("the address is not listed before the ports:\n%s", got)
	}
}

func TestStatusFormatSharedOnly(t *testing.T) {
	got := Status{Mode: ModeShared, Active: PortShared, Shared: &SharedStatus{Port: "MAC1"}}.Format()
	if strings.Contains(got, "PHY:") || !strings.Contains(got, "MAC1, RMII, NC-SI") {
		t.Errorf("a board without a dedicated port shows:\n%s", got)
	}
}
