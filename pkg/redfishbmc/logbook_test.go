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

// records for the groups of the logbook, as they are written.
var (
	recSystem  = []slog.Attr{slog.String(keys.Component, "net")}
	recPower   = []slog.Attr{slog.String(keys.Component, "chassis"), slog.String("from", "on"), slog.String("to", "off")}
	recFailed  = event("login-failed", "root", "")
	recLogin   = event("login", "op", "")
	recEnded   = event("session-ended", "op", "root")
	recOwn     = event("password-changed", "op", "op")
	recChanged = event("password-changed", "op", "root")
	recConsole = event("password-changed", "op", "")
	recCreated = event("account-created", "op", "")
	recAction  = []slog.Attr{slog.String("user", "admin"), slog.String(keys.Component, "redfish")}
)

func event(kind, subject, actor string) []slog.Attr {
	attrs := []slog.Attr{slog.String(keys.Component, "identity"), slog.String("event", kind), slog.String("subject", subject)}
	if actor != "" {
		attrs = append(attrs, slog.String("actor", actor))
	}
	return attrs
}

// TestLogbookGroups fills the logbook with one kind of record after others
// were written: those of its own group make room, the others do not.
func TestLogbookGroups(t *testing.T) {
	groups := [][][]slog.Attr{
		{recSystem, recPower, nil, {slog.String(keys.Component, "identity")}},
		{recFailed},
		{recLogin, recEnded, recOwn},
		{recChanged, recConsole, recCreated, recAction},
	}
	const size, share = 32, 8
	for i, group := range groups {
		for _, flood := range group {
			l := redfishbmc.NewLogbook(size)
			for o, other := range groups {
				for n := range share {
					_ = l.Append(entry(slog.LevelInfo, fmt.Sprint(o), other[n%len(other)]...))
				}
			}
			for range 10 * size {
				_ = l.Append(entry(slog.LevelInfo, "flood", flood...))
			}
			count := map[string]int{}
			last := uint64(0)
			for _, e := range l.Entries() {
				count[e.Message]++
				if e.ID <= last {
					t.Fatalf("number %d after %d", e.ID, last)
				}
				last = e.ID
			}
			for o := range groups {
				want := share
				if o == i {
					want = 0
				}
				if got := count[fmt.Sprint(o)]; got != want {
					t.Errorf("%v: %d records of group %d are left, want %d", flood, got, o, want)
				}
			}
			if count["flood"] != share {
				t.Errorf("%v: %d records of the flood, want %d", flood, count["flood"], share)
			}
		}
	}
}

// TestLogbookLendsRoom has a group use all of the logbook, and give it back.
func TestLogbookLendsRoom(t *testing.T) {
	const size = 32
	l := redfishbmc.NewLogbook(size)
	for range 2 * size {
		_ = l.Append(entry(slog.LevelInfo, "login", recLogin...))
	}
	if got := len(l.Entries()); got != size {
		t.Fatalf("%d records in an empty logbook of %d", got, size)
	}
	for i := range size {
		_ = l.Append(entry(slog.LevelInfo, "failed", recFailed...))
		_ = l.Append(entry(slog.LevelInfo, fmt.Sprint("change", i), recChanged...))
	}
	count := map[string]int{}
	for _, e := range l.Entries() {
		count[e.Message]++
	}
	if count["login"] < 10 || count["login"] > 11 || count["failed"] < 10 || count["failed"] > 11 || len(l.Entries()) != size {
		t.Errorf("three groups with much to say have %v, want them to share", count)
	}
	if count["change0"] != 0 || count[fmt.Sprint("change", size-1)] != 1 {
		t.Errorf("not the latest of a group stay: %v", count)
	}
}
