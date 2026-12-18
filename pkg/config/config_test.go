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
