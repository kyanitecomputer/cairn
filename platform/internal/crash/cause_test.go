// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package crash

import "testing"

type flags uint32

func (f flags) String() string {
	return map[flags]string{1: "srst", 2: "extrst", 4: "wdt1", 8: "wdt2", 12: "wdt1+wdt2"}[f]
}

func TestCause(t *testing.T) {
	for _, tt := range []struct {
		status flags
		want   string
	}{
		{0, "unknown"},
		{1, "power-on (srst)"},
		{1 | 4, "power-on (srst)"}, // the loader reset the chip on the way
		{2, "external (extrst)"},
		{8, "watchdog (wdt2)"},
		{12, "watchdog (wdt1+wdt2)"},
	} {
		r := Cause(tt.status, 1, 2, 12, uint32(tt.status))
		if got := ResetWords(r); got != tt.want || r.Raw != uint32(tt.status) {
			t.Errorf("flags %#x: %q, raw %#x, want %q", uint32(tt.status), got, r.Raw, tt.want)
		}
	}
}
