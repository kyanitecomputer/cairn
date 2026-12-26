// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package buildinfo

import (
	"runtime/debug"
	"slices"
	"testing"
)

func TestResolve(t *testing.T) {
	tests := []struct {
		name    string
		in      []Component
		vcs     string
		variant string
		want    []Component
	}{
		{
			name: "linker set",
			in:   []Component{{"cairn", "abc"}, {"core", "def"}},
			vcs:  "123",
			want: []Component{{"cairn", "abc"}, {"core", "def"}},
		},
		{
			name: "cairn from vcs",
			in:   []Component{{"cairn", ""}, {"core", ""}},
			vcs:  "123",
			want: []Component{{"cairn", "123"}, {"core", Unknown}},
		},
		{
			name:    "development build",
			in:      []Component{{"cairn", "abc"}, {"core", "def"}},
			variant: "+openbridges",
			want:    []Component{{"cairn", "abc+openbridges"}, {"core", "def"}},
		},
		{
			name:    "development build without a revision",
			in:      []Component{{"cairn", ""}},
			variant: "+openbridges",
			want:    []Component{{"cairn", Unknown + "+openbridges"}},
		},
		{
			name: "nothing recorded",
			in:   []Component{{"cairn", ""}, {"tamago", ""}},
			want: []Component{{"cairn", Unknown}, {"tamago", Unknown}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolve(slices.Clone(tt.in), tt.vcs, tt.variant)
			if !slices.Equal(got, tt.want) {
				t.Errorf("resolve() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRevisionFromSettings(t *testing.T) {
	tests := []struct {
		name     string
		settings []debug.BuildSetting
		want     string
	}{
		{"none", nil, ""},
		{"clean", []debug.BuildSetting{{Key: "vcs.revision", Value: "abc"}, {Key: "vcs.modified", Value: "false"}}, "abc"},
		{"dirty", []debug.BuildSetting{{Key: "vcs.modified", Value: "true"}, {Key: "vcs.revision", Value: "abc"}}, "abc-dirty"},
		{"modified without revision", []debug.BuildSetting{{Key: "vcs.modified", Value: "true"}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := revisionFromSettings(tt.settings); got != tt.want {
				t.Errorf("revisionFromSettings() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestComponentsComplete(t *testing.T) {
	for _, c := range Components() {
		if c.Name == "" || c.Revision == "" {
			t.Errorf("incomplete component %+v", c)
		}
	}
}

func TestShort(t *testing.T) {
	for in, want := range map[string]string{
		"0123456789abcdef0123456789abcdef01234567":             "0123456789ab",
		"0123456789abcdef0123456789abcdef01234567+openbridges": "0123456789ab+openbridges",
		"local":               "local",
		"unknown+openbridges": "unknown+openbridges",
		"":                    "",
	} {
		if got := Short(in); got != want {
			t.Errorf("Short(%q) = %q, want %q", in, got, want)
		}
	}
}
