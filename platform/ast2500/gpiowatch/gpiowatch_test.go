// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package gpiowatch

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPinName(t *testing.T) {
	for pin, want := range map[int]string{
		0: "A0", 25: "D1", 56: "H0", 134: "Q6", 139: "R3", 191: "X7", 192: "Y0", 207: "Z7", 208: "AA0", 216: "AB0", 231: "AC7",
	} {
		if got := PinName(pin); got != want {
			t.Errorf("PinName(%d) = %q, want %q", pin, got, want)
		}
	}
}

func report(w *Watch) []string {
	var lines []string
	w.Report(func(s string) { lines = append(lines, s) })
	return lines
}

func TestChanges(t *testing.T) {
	tests := []struct {
		name string
		bank int
		from uint32
		to   uint32
		want string // the first line
	}{
		{"nothing", 1, 5, 5, "changes: 0 on 0 pins, the first 0 shown"},
		{"power good rises", 1, 0, 1 << 24, "H0 PGOOD 0→1 at 12.345 s"},
		{"button pressed", 0, 1 << 24, 0, "D0 PWRBTN_IN# 1→0 at 12.345 s"},
		{"without a name", 4, 0, 1 << 11, "R3 0→1 at 12.345 s"},
		{"last pin", 7, 0, 1 << 7, "AC7 LPCRST# 0→1 at 12.345 s"},
		{"reserved bits of the last bank", 7, 0, 1<<8 | 1<<31, "changes: 0 on 0 pins, the first 0 shown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := New()
			var s Sample
			s[tt.bank] = tt.from
			w.Add(0, s)
			s[tt.bank] = tt.to
			w.Add(12345*time.Millisecond, s)
			if got := report(w)[0]; got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// TestBounded has every bit change with every sample: the output stays
// bounded, no pin displaces another, and a late change of a quiet pin shows.
func TestBounded(t *testing.T) {
	const samples = 10000
	quiet := uint32(1 << 24) // H0
	w := New()
	size := cap(w.kept)
	for i := range samples {
		var s Sample
		for bank := range s {
			s[bank] = -uint32(i & 1)
		}
		s[1] &^= quiet
		if i == samples-1 {
			s[1] |= quiet
		}
		w.Add(time.Duration(i)*time.Millisecond, s)
	}
	if cap(w.kept) != size {
		t.Errorf("the buffer grew from %d to %d", size, cap(w.kept))
	}
	lines := report(w)
	if limit := size + pins/perLine + 1 + tachCount + 3; len(lines) > limit {
		t.Errorf("%d lines, want at most %d", len(lines), limit)
	}
	if want := "H0 PGOOD 0→1 at 9.999 s"; !slices.Contains(lines, want) {
		t.Errorf("no line %q", want)
	}
	shown := 0
	for _, l := range lines {
		if strings.HasPrefix(l, "D0 PWRBTN_IN# ") {
			shown++
		}
	}
	if shown != signalChanges {
		t.Errorf("%d changes of D0 shown, want %d", shown, signalChanges)
	}
}

func TestTachAndSampling(t *testing.T) {
	const limit = "a tach above 498 Hz, half the sampling rate, shows a lower value here"
	tests := []struct {
		name  string
		hertz int // of tach 2, sampled every 1 ms
		want  string
	}{
		{"50 Hz", 50, "tach 2: 200 edges, 50.0 Hz"},
		{"aliased", 900, "tach 2: 400 edges, 100.0 Hz"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := New()
			for i := range 2001 {
				var s Sample
				if i*tt.hertz%1000 >= 500 {
					s[3] = 1 << 18
				}
				at := time.Duration(i) * time.Millisecond
				if i == 2000 {
					at += 7 * time.Millisecond
				}
				w.Add(at, s)
			}
			lines := report(w)
			for _, want := range []string{tt.want, limit} {
				if !slices.Contains(lines, want) {
					t.Errorf("no line %q in\n%s", want, strings.Join(lines, "\n"))
				}
			}
			want := "sampled 2001 times in 2.007 s, 997/s, longest gap 8.0 ms at 1.999 s: a shorter pulse can be missing"
			if got := lines[len(lines)-1]; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

func TestReportWithoutSamples(t *testing.T) {
	want := "sampled 0 times in 0.000 s, 0/s, longest gap 0.0 ms at 0.000 s: a shorter pulse can be missing"
	if lines := report(New()); lines[len(lines)-1] != want {
		t.Errorf("got %q, want %q", lines[len(lines)-1], want)
	}
}
