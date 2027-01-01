// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package configcmd

import (
	"net/netip"
	"strings"
	"testing"

	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/core/cfgstore"
)

func setup(t *testing.T, opt Options) (func(args ...string) (string, error), *config.Manager) {
	t.Helper()
	store, err := cfgstore.OpenRAM(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	m := config.New(store, config.Defaults{
		Hostname: "mj11",
		MgmtIP:   netip.MustParsePrefix("192.168.0.2/24"),
		MgmtMAC:  [6]byte{0xd8, 0x5e, 0xd3, 0x12, 0x3f, 0x13},
	})
	cmd := Command(m.NewEditor(), opt)
	return func(args ...string) (string, error) { return cmd.Run(args) }, m
}

func TestConfigSetSaveGet(t *testing.T) {
	var saved []string
	run, m := setup(t, Options{Persistent: true, Saved: func(n []string) { saved = n }})

	if out, err := run("set", "hostname", "x"); err != nil || !strings.Contains(out, "staged") {
		t.Fatalf("set = %q, %v", out, err)
	}
	if out, _ := run("get", "hostname"); !strings.Contains(out, "x") || !strings.Contains(out, "pending") {
		t.Errorf("get after set = %q", out)
	}
	if m.Hostname() != "mj11" {
		t.Error("set reached the configuration before save")
	}
	out, err := run("save")
	if err != nil || !strings.Contains(out, "saved: hostname") || !strings.Contains(out, "apply at the next boot") || strings.Contains(out, "volatile") {
		t.Fatalf("save = %q, %v", out, err)
	}
	if m.Hostname() != "x" || len(saved) != 1 || saved[0] != "hostname" {
		t.Errorf("hostname %q, Saved called with %v", m.Hostname(), saved)
	}
	if out, _ := run("get"); !strings.Contains(out, "hostname       x") || !strings.Contains(out, "(saved)") || !strings.Contains(out, "(default)") {
		t.Errorf("get = %q", out)
	}
	if out, _ := run("save"); out != "nothing staged" {
		t.Errorf("second save = %q", out)
	}
}

func TestConfigVolatileStoreSaysSo(t *testing.T) {
	run, _ := setup(t, Options{})
	_, _ = run("set", "hostname", "x")
	if out, _ := run("save"); !strings.Contains(out, "volatile") || strings.Contains(out, "apply") {
		t.Errorf("save = %q", out)
	}
}

func TestConfigErrors(t *testing.T) {
	run, _ := setup(t, Options{})
	for _, args := range [][]string{
		{"set", "hostname", "bad name"},
		{"set", "nope", "x"},
		{"unset", "nope"},
		{"get", "nope"},
	} {
		if _, err := run(args...); err == nil {
			t.Errorf("config %v: no error", args)
		}
	}
	for _, args := range [][]string{{"set", "hostname"}, {"set"}, {"unset"}, {"frob"}, {"get", "a", "b"}} {
		if out, err := run(args...); err != nil || !strings.HasPrefix(out, "usage:") {
			t.Errorf("config %v = %q, %v; want usage", args, out, err)
		}
	}
}

func TestConfigDiscardAndUnset(t *testing.T) {
	run, m := setup(t, Options{Persistent: true})
	_, _ = run("set", "hostname", "x")
	if out, _ := run("discard"); !strings.Contains(out, "dropped") {
		t.Errorf("discard = %q", out)
	}
	if out, _ := run("save"); out != "nothing staged" {
		t.Errorf("save after discard = %q", out)
	}
	_, _ = run("set", "hostname", "x")
	_, _ = run("save")
	_, _ = run("unset", "hostname")
	if out, _ := run("get", "hostname"); !strings.Contains(out, "pending removal") {
		t.Errorf("get = %q", out)
	}
	_, _ = run("save")
	if m.Hostname() != "mj11" {
		t.Errorf("Hostname = %q after unset", m.Hostname())
	}
}
