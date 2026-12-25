// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package config

import (
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"src.kyanite.computer/core/cfgstore"
)

func TestLogAttrs(t *testing.T) {
	store, err := cfgstore.OpenRAM(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	m := New(store, Defaults{
		Hostname: "bmc",
		MgmtIP:   netip.MustParsePrefix("10.0.0.2/24"),
		MgmtMAC:  [6]byte{2, 0, 0, 0, 0, 0xab},
	})
	want := map[string]string{"hostname": "bmc", "mgmt_ip": "10.0.0.2/24", "mac": "02:00:00:00:00:ab", "mgmt_iface": "dedicated"}
	attrs := m.LogAttrs()
	if len(attrs) != len(want) {
		t.Fatalf("%d attrs, want %d", len(attrs), len(want))
	}
	var parts []string
	for _, a := range attrs {
		if got := a.Value.String(); got != want[a.Key] {
			t.Errorf("%s = %q, want %q", a.Key, got, want[a.Key])
		}
		parts = append(parts, a.Key+"="+a.Value.String())
	}
	// The attributes carry the same facts as the summary.
	if got := strings.Join(parts, " "); got != m.SystemSummary() {
		t.Errorf("attrs %q differ from summary %q", got, m.SystemSummary())
	}
}

func TestMgmtInterface(t *testing.T) {
	store, err := cfgstore.OpenRAM(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	m := New(store, Defaults{})
	if got := m.MgmtInterface(); got != "dedicated" {
		t.Errorf("default = %q", got)
	}
	if err := m.SetMgmtInterface("shared"); err != nil {
		t.Fatal(err)
	}
	if got := m.MgmtInterface(); got != "shared" {
		t.Errorf("after Set = %q", got)
	}
	m = New(store, Defaults{MgmtInterface: "failover"})
	if got := m.MgmtInterface(); got != "shared" {
		t.Errorf("a stored name must win over the default, got %q", got)
	}
	store, _ = cfgstore.OpenRAM(1 << 20)
	if got := New(store, Defaults{MgmtInterface: "failover"}).MgmtInterface(); got != "failover" {
		t.Errorf("platform default = %q", got)
	}
}

func TestRedfishEnabled(t *testing.T) {
	for _, tc := range []struct {
		name string
		def  Defaults
		set  func(*Manager) error
		want bool
	}{
		{"on by default", Defaults{}, nil, true},
		{"factory opt-out", Defaults{RedfishOff: true}, nil, false},
		{"opted out", Defaults{}, func(m *Manager) error { return m.SetRedfishEnabled(false) }, false},
		{"opted in over the factory opt-out", Defaults{RedfishOff: true}, func(m *Manager) error { return m.SetRedfishEnabled(true) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := cfgstore.OpenRAM(1 << 20)
			if err != nil {
				t.Fatal(err)
			}
			m := New(store, tc.def)
			if tc.set != nil {
				if err := tc.set(m); err != nil {
					t.Fatal(err)
				}
			}
			if got := m.RedfishEnabled(); got != tc.want {
				t.Errorf("RedfishEnabled = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWebUIEnabled(t *testing.T) {
	for _, tc := range []struct {
		name string
		def  Defaults
		set  func(*Manager) error
		want bool
	}{
		{"off by default", Defaults{}, nil, false},
		{"on from the factory", Defaults{WebUIOn: true}, nil, true},
		{"turned on", Defaults{}, func(m *Manager) error { return m.SetWebUIEnabled(true) }, true},
		{"turned off", Defaults{WebUIOn: true}, func(m *Manager) error { return m.SetWebUIEnabled(false) }, false},
		{"unreadable", Defaults{}, func(m *Manager) error { return m.setString("sys.webui", "maybe") }, false},
		{"not Redfish", Defaults{}, func(m *Manager) error { return m.SetRedfishEnabled(true) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := cfgstore.OpenRAM(1 << 20)
			if err != nil {
				t.Fatal(err)
			}
			m := New(store, tc.def)
			if tc.set != nil {
				if err := tc.set(m); err != nil {
					t.Fatal(err)
				}
			}
			if got := m.WebUIEnabled(); got != tc.want {
				t.Errorf("WebUIEnabled = %v, want %v", got, tc.want)
			}
			if got := m.WebUIAtBoot(false); got != tc.def.WebUIOn {
				t.Errorf("WebUIAtBoot without a kept store = %v, want the default", got)
			}
			if !m.RedfishEnabled() {
				t.Error("Redfish is off")
			}
		})
	}
}

// TestRedfishChoiceNotStored: a store that takes no writes does not keep Redfish
// on, until the restart that the choice does not survive.
func TestRedfishChoiceNotStored(t *testing.T) {
	store, err := cfgstore.OpenRAM(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	for i, val := 0, make([]byte, 1024); len(val) > 0; i++ {
		if store.Set("fill."+strconv.Itoa(i), val) != nil {
			val = val[:len(val)/2]
		}
	}
	m := New(store, Defaults{})
	if err := m.SetRedfishEnabled(false); err == nil {
		t.Fatal("the full store took the setting")
	}
	if m.RedfishEnabled() {
		t.Error("Redfish is still on")
	}
	if !m.RedfishAtBoot(true) || !m.RedfishAtBoot(false) {
		t.Error("Redfish is not on again after a restart")
	}
}

// TestStoredMgmtIP: an address that an earlier version let in, but that the
// network stack does not start with, gives way to the default.
func TestStoredMgmtIP(t *testing.T) {
	for stored, want := range map[string]string{
		"10.1.2.3/24":         "10.1.2.3/24",
		"2001:db8::1/64":      "192.168.0.2/24",
		"::ffff:10.0.0.2/120": "192.168.0.2/24",
		"10.0.0.2/32":         "192.168.0.2/24",
		"garbage":             "192.168.0.2/24",
	} {
		m := newManager(t)
		if err := m.Store().Set("sys.mgmt_ip", []byte(stored)); err != nil {
			t.Fatal(err)
		}
		if got := m.MgmtIP().String(); got != want {
			t.Errorf("stored %q: MgmtIP = %s, want %s", stored, got, want)
		}
	}
}
