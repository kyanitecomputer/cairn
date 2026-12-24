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
	slow := LinkState{Up: true, Link: Link{SpeedMbps: 100}}
	mac1 := [6]byte{0x02, 0, 0, 0, 0, 3}
	iface := func(mac [6]byte, speed int, duplex bool) redfishbmc.Interface {
		return redfishbmc.Interface{
			ID: "eth0", MAC: mac, Up: speed > 0, SpeedMbps: speed, FullDuplex: duplex, DHCP: true,
			Origin: redfishbmc.OriginNone, Fallback: fallback,
		}
	}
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
		{"shared, the dedicated cable is out",
			Status{Mode: ModeShared, Active: PortShared, MAC: mac, Shared: &SharedStatus{MAC: mac1, Link: up}}, iface(mac1, 1000, true)},
		{"shared, only the dedicated port has a link",
			Status{Mode: ModeShared, Active: PortShared, MAC: mac, Link: up, Shared: &SharedStatus{MAC: mac1}}, iface(mac1, 0, false)},
		{"failover to the shared port keeps the address",
			Status{Mode: ModeFailover, Active: PortShared, MAC: mac, Shared: &SharedStatus{MAC: mac1, Link: slow}}, iface(mac, 100, false)},
		{"failover on the dedicated port",
			Status{Mode: ModeFailover, Active: PortDedicated, MAC: mac, Link: up, Shared: &SharedStatus{MAC: mac1, Link: slow}}, iface(mac, 1000, true)},
		{"dedicated with a sideband",
			Status{Mode: ModeDedicated, Active: PortDedicated, MAC: mac, Link: up, Shared: &SharedStatus{MAC: mac1, Link: slow}}, iface(mac, 1000, true)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.st.Fallback = fallback
			got := tt.st.Interface("eth0")
			if got.ID != tt.want.ID || got.MAC != tt.want.MAC || got.Up != tt.want.Up || got.SpeedMbps != tt.want.SpeedMbps ||
				got.FullDuplex != tt.want.FullDuplex || got.DHCP != tt.want.DHCP || got.Address != tt.want.Address ||
				got.Origin != tt.want.Origin || got.Gateway != tt.want.Gateway || !slices.Equal(got.DNS, tt.want.DNS) ||
				got.Fallback != tt.want.Fallback {
				t.Errorf("Interface = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestStatusOfConfig: Redfish reports the port and the fallback that the network
// was started with.
func TestStatusOfConfig(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Mode, cfg.MAC, cfg.DedicatedMAC = ModeShared, [6]byte{2, 0, 0, 0, 0, 1}, [6]byte{2, 0, 0, 0, 0, 2}
	cfg.Static = netip.MustParsePrefix("192.168.0.2/24")
	st := newStatus(cfg)
	if st.Mode != ModeShared || st.MAC != cfg.DedicatedMAC {
		t.Errorf("mode %s, MAC %x", st.Mode, st.MAC)
	}
	if got := st.Interface("eth0").Fallback; got != cfg.Static {
		t.Errorf("fallback %s, want %s", got, cfg.Static)
	}
}
