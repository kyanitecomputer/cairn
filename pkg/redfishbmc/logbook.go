// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc

import (
	"log/slog"
	"slices"
	"sync"

	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/core/telemetry"
	"src.kyanite.computer/core/telemetry/keys"
)

// DefaultLogbookSize is the default number of records a [Logbook] keeps. The
// log collection expands every member into one response, so this bounds the
// size of a response too.
const DefaultLogbookSize = 256

// logUser is the attribute of a record that names the user who caused it with
// a Redfish action.
const logUser = "user"

// Logbook keeps the last log records in RAM with numbers that only grow. It
// is the telemetry journal of a BMC that has no stored one yet, and
// implements [Logs]: what it keeps is lost at every restart, which is the gap
// the LogService says so about.
//
// The records belong to groups by who can cause them, and each group has a
// quarter of the logbook for sure. It may use the room that others leave, and
// loses its oldest records first when they need it. So nobody can push out
// the record of a change by an Administrator with logins, right or wrong.
type Logbook struct {
	mu   sync.Mutex
	size int
	recs []logRecord // by ID
	next uint64
}

type logRecord struct {
	LogEntry
	group logGroup
}

type logGroup int

const (
	groupSystem  logGroup = iota
	groupFailed           // failed logins, which need no account
	groupLogins           // what any account can do: logins, ends of sessions, own passwords
	groupChanges          // by an Administrator, an Operator or the console
	logGroups
)

// groupOf returns the group of a record with attrs. Those of the accounts
// have the attributes of accountstore.Audit.
func groupOf(attrs []slog.Attr) logGroup {
	var component, event, subject, actor, user string
	for _, a := range attrs {
		switch v := a.Value.String(); a.Key {
		case keys.Component:
			component = v
		case "event":
			event = v
		case "subject":
			subject = v
		case "actor":
			actor = v
		case logUser:
			user = v
		}
	}
	if component == "identity" {
		switch identity.EventKind(event) {
		case identity.EventLoginFailed:
			return groupFailed
		case identity.EventLogin, identity.EventSessionEnded:
			return groupLogins
		case identity.EventPasswordChanged:
			if actor == subject {
				return groupLogins
			}
			return groupChanges
		case "":
			return groupSystem
		}
		return groupChanges
	}
	if user != "" {
		return groupChanges
	}
	return groupSystem
}

// NewLogbook returns a logbook that keeps the last size records; a size below
// 1 keeps [DefaultLogbookSize].
func NewLogbook(size int) *Logbook {
	if size < 1 {
		size = DefaultLogbookSize
	}
	return &Logbook{size: size, recs: make([]logRecord, 0, size), next: 1}
}

// Append implements telemetry.Journal.
func (l *Logbook) Append(e telemetry.Entry) error {
	rec := logRecord{LogEntry{Time: e.Time, Level: severity(e.Level), Message: e.Message}, groupOf(e.Attrs)}
	for _, a := range e.Attrs {
		if a.Key == keys.Component {
			rec.Component = a.Value.String()
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	rec.ID = l.next
	l.next++
	if len(l.recs) == l.size {
		i := l.victim(rec.group)
		l.recs = slices.Delete(l.recs, i, i+1)
	}
	l.recs = append(l.recs, rec)
	return nil
}

// victim returns the record that makes room for one of group g: the oldest of
// the group that has the most, and of g itself if none has more. A group that
// has no more than its quarter thus loses none to another. l.mu must be held.
func (l *Logbook) victim(g logGroup) int {
	var n [logGroups]int
	for _, r := range l.recs {
		n[r.group]++
	}
	most := g
	for o := range logGroups {
		if n[o] > n[most] {
			most = o
		}
	}
	return slices.IndexFunc(l.recs, func(r logRecord) bool { return r.group == most })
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
	out := make([]LogEntry, len(l.recs))
	for i, r := range l.recs {
		out[i] = r.LogEntry
	}
	return out
}

// Clear implements [Logs]. Numbers go on counting: a client that read up to
// one must not take a later record for an earlier one.
func (l *Logbook) Clear() {
	l.mu.Lock()
	defer l.mu.Unlock()
	clear(l.recs)
	l.recs = l.recs[:0]
}

// Persistent implements [Logs]: a logbook is RAM.
func (l *Logbook) Persistent() bool { return false }
