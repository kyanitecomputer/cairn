// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc_test

import (
	"fmt"
	"log/slog"
	"testing"
	"time"

	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/core/telemetry"
	"src.kyanite.computer/core/telemetry/keys"
)

func entry(level slog.Level, msg string, attrs ...slog.Attr) telemetry.Entry {
	return telemetry.Entry{Time: time.Unix(1700000000, 0), Level: level, Message: msg, Attrs: attrs}
}

func TestLogbook(t *testing.T) {
	l := redfishbmc.NewLogbook(3)
	if got := l.Entries(); len(got) != 0 {
		t.Fatalf("a new logbook holds %d entries", len(got))
	}
	for i := 1; i <= 5; i++ {
		if err := l.Append(entry(slog.LevelInfo, fmt.Sprint("m", i))); err != nil {
			t.Fatal(err)
		}
	}
	// The oldest two were dropped, and the numbers did not start again.
	got := l.Entries()
	if len(got) != 3 || got[0].ID != 3 || got[0].Message != "m3" || got[2].ID != 5 || got[2].Message != "m5" {
		t.Errorf("Entries = %+v", got)
	}
	l.Clear()
	if got := l.Entries(); len(got) != 0 {
		t.Errorf("%d entries after Clear", len(got))
	}
	_ = l.Append(entry(slog.LevelInfo, "after"))
	if got := l.Entries(); len(got) != 1 || got[0].ID != 6 {
		t.Errorf("Entries after Clear = %+v, want the numbering to go on", got)
	}
	if l.Persistent() {
		t.Error("a RAM logbook says it is persistent")
	}
}

func TestLogbookEntry(t *testing.T) {
	tests := []struct {
		name  string
		level slog.Level
		attrs []slog.Attr
		want  redfishbmc.Severity
		comp  string
	}{
		{"debug", slog.LevelDebug, nil, redfishbmc.SeverityOK, ""},
		{"info", slog.LevelInfo, []slog.Attr{slog.String(keys.Component, "net")}, redfishbmc.SeverityOK, "net"},
		{"warn", slog.LevelWarn, []slog.Attr{slog.String("other", "x")}, redfishbmc.SeverityWarning, ""},
		{"error", slog.LevelError, nil, redfishbmc.SeverityCritical, ""},
		{"above error", slog.LevelError + 4, nil, redfishbmc.SeverityCritical, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := redfishbmc.NewLogbook(0)
			_ = l.Append(entry(tt.level, "msg", tt.attrs...))
			got := l.Entries()[0]
			if got.Level != tt.want || got.Component != tt.comp || got.Message != "msg" || !got.Time.Equal(time.Unix(1700000000, 0)) {
				t.Errorf("entry = %+v", got)
			}
		})
	}
}

func TestLogbookSize(t *testing.T) {
	l := redfishbmc.NewLogbook(0)
	for range redfishbmc.DefaultLogbookSize + 10 {
		_ = l.Append(entry(slog.LevelInfo, "m"))
	}
	if got := len(l.Entries()); got != redfishbmc.DefaultLogbookSize {
		t.Errorf("%d entries, want the default size %d", got, redfishbmc.DefaultLogbookSize)
	}
}
