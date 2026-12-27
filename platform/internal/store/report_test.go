// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package store

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chip := newChip()
		s := mounted(t, chip)
		out := Report(s.Status())
		for _, want := range []string{
			"Region:     0x1e00000 - 0x2000000 (2048 KiB), above the 16384 KiB of firmware",
			"MT25QL256ABA, 32 MiB, status register 0x00 (no block protection)",
			"erase 64 KiB, record 4096 B",
			"mounted, formatted at this boot (the area was blank), in ",
			"1 of 224 records used, 0 compactions since the format; 32 erase blocks",
			"Mount:      no damaged records\n",
			"Flash I/O:  since boot ",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("report lacks %q:\n%s", want, out)
			}
		}
		again := Report(mounted(t, chip).Status())
		if !strings.Contains(again, "Volume:     mounted, in ") {
			t.Errorf("report of a remount:\n%s", again)
		}
	})
}

func TestReportOfAVolumeThatDoesNotMount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chip := newChip()
		clear(chip.Data()[testChip-testRegion:][:64])
		s, err := Attach(testConfig(chip))
		if err != nil {
			t.Fatal(err)
		}
		_ = s.Mount()
		if out := Report(s.Status()); !strings.Contains(out, "not mounted") || strings.Contains(out, "Journal:") {
			t.Errorf("report:\n%s", out)
		}
	})
}

func TestReportOfTheMountTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := testConfig(newChip())
		var now time.Time
		cfg.Now = func() time.Time {
			now = now.Add(1234567 * time.Microsecond)
			return now
		}
		s, err := Attach(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Mount(); err != nil {
			t.Fatal(err)
		}
		if out := Report(s.Status()); !strings.Contains(out, "(the area was blank), in 1.235s\n") {
			t.Errorf("report lacks the mount time:\n%s", out)
		}
	})
}
