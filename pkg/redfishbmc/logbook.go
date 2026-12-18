// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc

import (
	"log/slog"
	"sync"

	"src.kyanite.computer/core/telemetry"
	"src.kyanite.computer/core/telemetry/keys"
)

// DefaultLogbookSize is the default number of records a [Logbook] keeps. The
// log collection expands every member into one response, so this bounds the
// size of a response too.
const DefaultLogbookSize = 256

// Logbook keeps the last log records in RAM with numbers that only grow. It
// is the telemetry journal of a BMC that has no stored one yet, and
// implements [Logs]: what it keeps is lost at every restart, which is the gap
// the LogService says so about.
type Logbook struct {
	mu   sync.Mutex
	buf  []LogEntry
	head int
	used int
	next uint64
}

// NewLogbook returns a logbook that keeps the last size records; a size below
// 1 keeps [DefaultLogbookSize].
func NewLogbook(size int) *Logbook {
	if size < 1 {
		size = DefaultLogbookSize
	}
	return &Logbook{buf: make([]LogEntry, size), next: 1}
}

// Append implements telemetry.Journal.
func (l *Logbook) Append(e telemetry.Entry) error {
	rec := LogEntry{Time: e.Time, Level: severity(e.Level), Message: e.Message}
	for _, a := range e.Attrs {
		if a.Key == keys.Component {
			rec.Component = a.Value.String()
		}
	}
	l.mu.Lock()
	rec.ID = l.next
	l.next++
	l.buf[l.head] = rec
	l.head = (l.head + 1) % len(l.buf)
	l.used = min(l.used+1, len(l.buf))
	l.mu.Unlock()
	return nil
}

func severity(l slog.Level) Severity {
	switch {
	case l >= slog.LevelError:
		return SeverityCritical
	case l >= slog.LevelWarn:
		return SeverityWarning
	}
	return SeverityOK
}

// Entries implements [Logs].
func (l *Logbook) Entries() []LogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]LogEntry, l.used)
	start := (l.head - l.used + len(l.buf)) % len(l.buf)
	for i := range out {
		out[i] = l.buf[(start+i)%len(l.buf)]
	}
	return out
}

// Clear implements [Logs]. Numbers go on counting: a client that read up to
// one must not take a later record for an earlier one.
func (l *Logbook) Clear() {
	l.mu.Lock()
	l.head, l.used = 0, 0
	clear(l.buf)
	l.mu.Unlock()
}

// Persistent implements [Logs]: a logbook is RAM.
func (l *Logbook) Persistent() bool { return false }
