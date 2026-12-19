// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package config

import (
	"net/netip"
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
	want := map[string]string{"hostname": "bmc", "mgmt_ip": "10.0.0.2/24", "mac": "02:00:00:00:00:ab"}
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
