// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"net/netip"
	"slices"
	"testing"

	"src.kyanite.computer/cairn/pkg/redfishbmc"
)

func TestStatusInterface(t *testing.T) {
	mac := [6]byte{0x02, 0, 0, 0, 0, 2}
	fallback := netip.MustParsePrefix("192.168.0.2/24")
	lease := AddrState{
		Source: SourceDHCP, Prefix: netip.MustParsePrefix("10.20.30.40/24"),
		Gateway: netip.MustParseAddr("10.20.30.1"), DNS: []netip.Addr{netip.MustParseAddr("10.20.0.53")},
	}
	up := LinkState{Up: true, Link: Link{SpeedMbps: 1000, FullDuplex: true}}
	tests := []struct {
		name string
		st   Status
		want redfishbmc.Interface
	}{
		{"no link, no address", Status{MAC: mac, Addr: AddrState{Source: SourceNone}},
			redfishbmc.Interface{ID: "eth0", MAC: mac, DHCP: true, Origin: redfishbmc.OriginNone, Fallback: fallback}},
		{"up with a lease", Status{MAC: mac, Link: up, Addr: lease},
			redfishbmc.Interface{
				ID: "eth0", MAC: mac, Up: true, SpeedMbps: 1000, FullDuplex: true, DHCP: true,
				Address: lease.Prefix, Origin: redfishbmc.OriginDHCP, Gateway: lease.Gateway, DNS: lease.DNS, Fallback: fallback,
			}},
		{"up with the static fallback", Status{MAC: mac, Link: up, Addr: AddrState{Source: SourceStatic, Prefix: fallback}},
			redfishbmc.Interface{
				ID: "eth0", MAC: mac, Up: true, SpeedMbps: 1000, FullDuplex: true, DHCP: true,
				Address: fallback, Origin: redfishbmc.OriginStatic, Fallback: fallback,
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.st.Interface("eth0", fallback)
			if got.ID != tt.want.ID || got.MAC != tt.want.MAC || got.Up != tt.want.Up || got.SpeedMbps != tt.want.SpeedMbps ||
				got.FullDuplex != tt.want.FullDuplex || got.DHCP != tt.want.DHCP || got.Address != tt.want.Address ||
				got.Origin != tt.want.Origin || got.Gateway != tt.want.Gateway || !slices.Equal(got.DNS, tt.want.DNS) ||
				got.Fallback != tt.want.Fallback {
				t.Errorf("Interface = %+v, want %+v", got, tt.want)
			}
		})
	}
}
