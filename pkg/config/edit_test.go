// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package config

import (
	"errors"
	"net/netip"
	"slices"
	"testing"
	"time"

	"src.kyanite.computer/core/cfgstore"
)

func newManager(t *testing.T) *Manager {
	t.Helper()
	store, err := cfgstore.OpenRAM(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	return New(store, Defaults{
		Hostname: "mj11",
		MgmtIP:   netip.MustParsePrefix("192.168.0.2/24"),
		MgmtMAC:  [6]byte{0xd8, 0x5e, 0xd3, 0x12, 0x3f, 0x13},

		MgmtInterfaces: []string{"dedicated", "shared", "failover"},
		PanelButtons:   true,
		Host:           true,
	})
}

func TestEditorSetRejects(t *testing.T) {
	tests := []struct {
		name, value string
		want        error
	}{
		{"nope", "x", ErrUnknownSetting},
		{SettingPanelButtons, "off", ErrInvalidValue},
		{SettingPowerRestore, "on", ErrInvalidValue},
		{SettingPowerOnDelay, "-1", ErrInvalidValue},
		{SettingPowerOnDelay, "601", ErrInvalidValue},
		{SettingPowerOnDelay, "5s", ErrInvalidValue},
		{SettingHostname, "", ErrInvalidValue},
		{SettingHostname, "-bad", ErrInvalidValue},
		{SettingHostname, "bad-", ErrInvalidValue},
		{SettingHostname, "has space", ErrInvalidValue},
		{SettingHostname, "under_score", ErrInvalidValue},
		{SettingHostname, "a..b", ErrInvalidValue},
		{SettingHostname, "ünï", ErrInvalidValue},
		{SettingHostname, string(make([]byte, 64)), ErrInvalidValue},
		{SettingMgmtIP, "10.0.0.2", ErrInvalidValue},
		{SettingMgmtIP, "0.0.0.0/0", ErrInvalidValue},
		{SettingMgmtIP, "224.0.0.1/24", ErrInvalidValue},
		{SettingMgmtIP, "127.0.0.1/8", ErrInvalidValue},
		{SettingMgmtIP, "fe80::1%eth0/64", ErrInvalidValue},
		{SettingMgmtIP, "2001:db8::1/64", ErrInvalidValue},
		{SettingMgmtIP, "::ffff:10.0.0.2/120", ErrInvalidValue},
		{SettingMgmtIP, "10.0.0.2/31", ErrInvalidValue},
		{SettingMgmtMAC, "01:00:5e:00:00:01", ErrInvalidValue},
		{SettingMgmtMAC, "00:00:00:00:00:00", ErrInvalidValue},
		{SettingMgmtMAC, "d8:5e:d3:12:3f", ErrInvalidValue},
		{SettingMgmtIface, "sahred", ErrInvalidValue},
		{SettingMgmtMAC, "zz:5e:d3:12:3f:13", ErrInvalidValue},
	}
	for _, tt := range tests {
		ed := newManager(t).NewEditor()
		if err := ed.Set(tt.name, tt.value); !errors.Is(err, tt.want) {
			t.Errorf("Set(%q, %q) error = %v, want %v", tt.name, tt.value, err, tt.want)
		}
		if p := ed.Pending(); len(p) != 0 {
			t.Errorf("Set(%q, %q) staged %v", tt.name, tt.value, p)
		}
	}
}

func TestEditorStagesUntilSave(t *testing.T) {
	m := newManager(t)
	ed := m.NewEditor()
	for _, kv := range [][2]string{
		{SettingHostname, "BMC-One.Example"},
		{SettingMgmtIP, "10.1.2.3/23"},
		{SettingMgmtMAC, "02:AA:BB:CC:DD:EE"},
		{SettingMgmtIface, "Failover"},
		{SettingPanelButtons, "disabled"},
		{SettingPowerRestore, RestoreLast},
		{SettingPowerOnDelay, "030"},
	} {
		if err := ed.Set(kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	if m.Hostname() != "mj11" || m.MgmtIP().String() != "192.168.0.2/24" {
		t.Error("a staged change reached the configuration")
	}
	if v, _ := ed.Get(SettingHostname); v.Value != "bmc-one.example" || v.Source != FromPending {
		t.Errorf("Get = %+v", v)
	}
	saved, err := ed.Save()
	if err != nil || !slices.Equal(saved, Settings()) {
		t.Fatalf("Save = %v, %v", saved, err)
	}
	if m.Hostname() != "bmc-one.example" || m.MgmtIP().String() != "10.1.2.3/23" || macString(m.MgmtMAC()) != "02:aa:bb:cc:dd:ee" || m.MgmtInterface() != "failover" {
		t.Errorf("after save: %s", m.SystemSummary())
	}
	if len(ed.Pending()) != 0 {
		t.Error("saved settings are still staged")
	}
	if v, _ := ed.Get(SettingMgmtIP); v.Source != FromStore {
		t.Errorf("source after save = %s", v.Source)
	}
}

func TestEditorSaveSkipsWhatDidNotChange(t *testing.T) {
	m := newManager(t)
	ed := m.NewEditor()
	_ = ed.Set(SettingHostname, "x")
	if saved, err := ed.Save(); err != nil || len(saved) != 1 {
		t.Fatalf("first save = %v, %v", saved, err)
	}
	_ = ed.Set(SettingHostname, "x")
	if saved, err := ed.Save(); err != nil || len(saved) != 0 {
		t.Errorf("repeated save = %v, %v; want no write", saved, err)
	}
	_ = ed.Unset(SettingMgmtMAC)
	if saved, err := ed.Save(); err != nil || len(saved) != 0 {
		t.Errorf("removing what is not stored = %v, %v", saved, err)
	}
}

func TestEditorUnsetReturnsToTheDefault(t *testing.T) {
	m := newManager(t)
	ed := m.NewEditor()
	_ = ed.Set(SettingHostname, "other")
	if _, err := ed.Save(); err != nil {
		t.Fatal(err)
	}
	if err := ed.Unset(SettingHostname); err != nil {
		t.Fatal(err)
	}
	if v, _ := ed.Get(SettingHostname); !v.Removal || v.Value != "mj11" {
		t.Errorf("staged removal = %+v", v)
	}
	if m.Hostname() != "other" {
		t.Error("removal took effect before save")
	}
	if saved, err := ed.Save(); err != nil || !slices.Equal(saved, []string{SettingHostname}) {
		t.Fatalf("Save = %v, %v", saved, err)
	}
	if m.Hostname() != "mj11" {
		t.Errorf("Hostname = %q", m.Hostname())
	}
	if v, _ := ed.Get(SettingHostname); v.Source != FromDefault {
		t.Errorf("source = %s", v.Source)
	}
}

func TestEditorDiscard(t *testing.T) {
	m := newManager(t)
	ed := m.NewEditor()
	_ = ed.Set(SettingHostname, "x")
	ed.Discard()
	if saved, err := ed.Save(); err != nil || len(saved) != 0 {
		t.Errorf("Save after Discard = %v, %v", saved, err)
	}
	if m.Hostname() != "mj11" {
		t.Error("a discarded change was saved")
	}
}

// FuzzSettings checks that every value a setting accepts is stored and read
// back as the canonical form, which is itself accepted unchanged.
func FuzzSettings(f *testing.F) {
	for _, s := range []string{"mj11", "BMC-One.Example", "10.1.2.3/23", "::1/128", "2001:db8::2/64", "02:AA:BB:CC:DD:EE", "d8:5e:d3:12:3f:13", "", "-", "a.b.", "1.2.3.4/33"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		for _, s := range settings {
			canon, err := s.canon(newManager(t), v)
			if err != nil {
				continue
			}
			again, err := s.canon(newManager(t), canon)
			if err != nil || again != canon {
				t.Fatalf("%s: canon(%q) = %q, canon of that = %q, %v", s.name, v, canon, again, err)
			}
			m := newManager(t)
			ed := m.NewEditor()
			if err := ed.Set(s.name, v); err != nil {
				t.Fatalf("%s: Set(%q) after canon accepted it: %v", s.name, v, err)
			}
			if _, err := ed.Save(); err != nil {
				t.Fatalf("%s: Save: %v", s.name, err)
			}
			if got := s.get(m); got != canon {
				t.Fatalf("%s: stored %q, read back %q", s.name, canon, got)
			}
		}
	})
}

func TestPowerRestore(t *testing.T) {
	m := newManager(t)
	if m.PowerRestore() != RestoreOff || m.PowerOnDelay() != 0 || m.WasOn() {
		t.Errorf("factory settings: %s, %v, was on: %v", m.PowerRestore(), m.PowerOnDelay(), m.WasOn())
	}
	ed := m.NewEditor()
	if err := errors.Join(ed.Set(SettingPowerRestore, RestoreOn), ed.Set(SettingPowerOnDelay, "30")); err != nil {
		t.Fatal(err)
	}
	if _, err := ed.Save(); err != nil {
		t.Fatal(err)
	}
	if m.PowerRestore() != RestoreOn || m.PowerOnDelay() != 30*time.Second {
		t.Errorf("after save: %s, %v", m.PowerRestore(), m.PowerOnDelay())
	}
	for _, on := range []bool{true, false} {
		if err := m.KeepOn(on); err != nil || m.WasOn() != on {
			t.Errorf("KeepOn(%v) = %v, was on: %v", on, err, m.WasOn())
		}
	}
	without := New(m.Store(), Defaults{})
	if without.PowerRestore() != RestoreOff || !errors.Is(without.NewEditor().Set(SettingPowerRestore, RestoreOn), ErrInvalidValue) {
		t.Error("a BMC without a host takes the setting")
	}
}
