// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package eeprom_test

import (
	"strings"
	"testing"
)

// FuzzReport feeds arbitrary EEPROM contents to the report, which must not
// panic and must not pass a control character on to the terminal.
func FuzzReport(f *testing.F) {
	f.Add(image(4096))
	f.Add(image(32768))
	f.Add(append(image(16384), 0x55))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 1<<16 {
			return
		}
		out := report(&wrapping{data: data})
		for _, r := range strings.ReplaceAll(out, "\n", "") {
			if r < 0x20 || r == 0x7f {
				t.Fatalf("control character %#x in the report", r)
			}
		}
	})
}
