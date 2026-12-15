// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package banner

import (
	"strings"
	"testing"

	"src.kyanite.computer/cairn/pkg/buildinfo"
	"src.kyanite.computer/core/supervise"
)

func TestHeader(t *testing.T) {
	in := Info{Board: "Test Board", Runtime: "tamago/arm go1.27"}
	var b strings.Builder
	Header(&b, in)
	want := "\n" + Title + "\nTest Board / TamaGo (arm)\n" + strings.Repeat("=", len(Title)) + "\n\n"
	if b.String() != want {
		t.Fatalf("got %q, want %q", b.String(), want)
	}

	b.Reset()
	in.Board = strings.Repeat("x", 60)
	Header(&b, in)
	if rule := strings.Split(b.String(), "\n")[3]; len(rule) != len(in.Board)+len(" / TamaGo (arm)") {
		t.Fatalf("rule %q does not span the longest line", rule)
	}
}

func TestSystem(t *testing.T) {
	var b strings.Builder
	System(&b, Info{
		Board:   "B",
		SoC:     "S",
		Runtime: "tamago/arm go1.27",
		Sources: []buildinfo.Component{{Name: "cairn", Revision: "abc"}, {Name: "core", Revision: buildinfo.Unknown}},
	})
	want := "Board:   B\nSoC:     S\nRuntime: tamago/arm go1.27\nSources:\n" +
		"  cairn        abc\n  core         unknown\n\n"
	if b.String() != want {
		t.Fatalf("got %q, want %q", b.String(), want)
	}
}

func TestServices(t *testing.T) {
	sub := &supervise.Tree{Name: "net", Running: true, Children: []supervise.ChildInfo{{Name: "dhcp", Restart: supervise.Transient}}}
	tests := []struct {
		name string
		tree supervise.Tree
		want string
	}{
		{
			name: "before run",
			tree: supervise.Tree{Name: "cairn", Children: []supervise.ChildInfo{
				{Name: "telemetry", Restart: supervise.Permanent},
				{Name: "console", Restart: supervise.Temporary},
			}},
			want: "Services (supervisor cairn, one_for_one, not running yet):\n" +
				"  telemetry  permanent\n  console    temporary\n\n",
		},
		{
			name: "running with subtree",
			tree: supervise.Tree{Name: "cairn", Strategy: supervise.OneForAll, Running: true, Children: []supervise.ChildInfo{
				{Name: "console", Restart: supervise.Permanent, State: supervise.StateRunning},
				{Name: "net", Restart: supervise.Permanent, State: supervise.StateBackoff, Sub: sub},
			}},
			want: "Services (supervisor cairn, one_for_all):\n" +
				"  console  permanent  running\n  net      permanent  backoff\n" +
				"    dhcp  transient  idle\n\n",
		},
		{
			name: "empty",
			tree: supervise.Tree{Name: "x"},
			want: "Services (supervisor x, one_for_one, not running yet):\n\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var b strings.Builder
			Services(&b, tt.tree)
			if b.String() != tt.want {
				t.Fatalf("got:\n%s\nwant:\n%s", b.String(), tt.want)
			}
		})
	}
}

func TestCurrent(t *testing.T) {
	in := Current("B", "S")
	if in.Board != "B" || in.SoC != "S" || !strings.Contains(in.Runtime, "/") || len(in.Sources) == 0 {
		t.Fatalf("Current = %+v", in)
	}
}
