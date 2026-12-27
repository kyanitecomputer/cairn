// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build linux

package main

import (
	"os"
	"strings"
	"testing"

	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
)

func TestNetText(t *testing.T) {
	got := netText(redfishtest.New().Net.Ports)
	for _, want := range []string{
		"Port:      eth0 (simulated)",
		"Link:      up, 1000 Mbit/s full duplex",
		"MAC:       02:00:00:12:34:56",
		"Address:   10.0.2.15/24 (dhcp)",
		"Gateway:   10.0.2.2",
		"DNS:       10.0.2.3",
	} {
		if !strings.Contains(got, want+"\n") && !strings.HasSuffix(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
}

func TestRawTerminal(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "notatty")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := rawTerminal(f); err == nil {
		t.Error("a file is a terminal")
	}
}

func TestAdminPassword(t *testing.T) {
	for _, tc := range []struct {
		name     string
		env      *string
		in       string
		terminal bool
		want     string
		fail     string
	}{
		{"environment", ptr("from env"), "", false, "from env", ""},
		{"environment beats the terminal", ptr("from env"), twice("typed"), true, "from env", ""},
		{"typed twice", nil, twice("typed"), true, "typed", ""},
		{"typed differently", nil, "one\rtwo\r", true, "", "differ"},
		{"canceled", nil, "\x03", true, "", "canceled"},
		{"no terminal", nil, twice("typed"), false, "", "terminal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(passwordEnv, "")
			os.Unsetenv(passwordEnv)
			if tc.env != nil {
				t.Setenv(passwordEnv, *tc.env)
			}
			var out strings.Builder
			got, err := adminPassword("root", strings.NewReader(tc.in), &out, tc.terminal)
			if tc.fail != "" {
				if err == nil || !strings.Contains(err.Error(), tc.fail) {
					t.Fatalf("error %v, want %q", err, tc.fail)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("adminPassword = %q, %v, want %q", got, err, tc.want)
			}
			if strings.Contains(out.String(), "typed") {
				t.Error("the password was echoed")
			}
		})
	}
}

// twice is a password typed and repeated.
func twice(pw string) string { return pw + "\r" + pw + "\r" }

func ptr[T any](v T) *T { return &v }
