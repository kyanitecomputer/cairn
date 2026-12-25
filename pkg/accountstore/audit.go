// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package accountstore

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/core/telemetry/keys"
)

// Audit limits. What they keep out of the log is counted, and one record
// tells how many there were.
const (
	// FailureBurst failed logins are written one by one, whoever they come
	// from, and after that one record every FailureEvery.
	FailureBurst = 16
	FailureEvery = 5 * time.Minute
	// FailureWindow is how long after a logged failed login the next ones
	// from the same source are only counted. A source is what the store counts
	// failed logins by: an address, or the /64 of an IPv6 one.
	FailureWindow = 30 * time.Second

	// RepeatBurst logins to an account are written one by one, and after that
	// one record every RepeatEvery. Ends of sessions and changes of the own
	// password have the same limits, each for itself.
	RepeatBurst = 4
	RepeatEvery = 15 * time.Minute
	// The first login from a source that an account did not use for
	// SourceMemory is written all the same, for maxSources of them.
	SourceMemory = 24 * time.Hour
	maxSources   = 8
	// maxRepeats bounds what is being counted, far above what 32 accounts
	// need. What there is no room for is written.
	maxRepeats = 256
)

// Audit writes the events of an identity.Store to the log, which is the
// logbook of the device. It limits what someone without an account, or with
// any account, can cause over and over, as these records would push out the
// others and those of each other. What an Administrator or the console
// changes is always written.
//
// The logbook keeps only the message of a record, so it says who did what
// from where. It takes from the attributes event, subject and actor which
// group of records one belongs to.
type Audit struct {
	log   *slog.Logger
	now   func() time.Time
	known func(name string) bool

	mu       sync.Mutex
	failures *tally
	// failed has the sources whose failed login was written, and until when
	// others from them are only counted.
	failed  map[string]time.Time
	repeats map[repeatKey]*tally
}

// repeatKey is what has a limit of its own. It has the names, so that none is
// lost when events are counted.
type repeatKey struct {
	kind           identity.EventKind
	actor, subject string
}

// tally allows burst records at once and one more every interval, and counts
// the events in between.
type tally struct {
	burst    int
	interval time.Duration
	paid     time.Time            // until when the records so far use that up
	sources  map[string]time.Time // when each was last seen

	count   int // events since the last record; a timer writes them if not 0
	last    identity.Event
	several bool // they differ in more than the time
}

// NewAudit returns an Audit that writes to the default logger as the
// identity component. known tells whether an account has the name: a failed
// login with another one is written without it, as it may be a password typed
// in the wrong field and every account can read the log.
func NewAudit(known func(name string) bool) *Audit {
	return &Audit{
		log:      slog.With(slog.String(keys.Component, "identity")),
		now:      time.Now,
		known:    known,
		failures: &tally{burst: FailureBurst, interval: FailureEvery},
		failed:   map[string]time.Time{},
		repeats:  map[repeatKey]*tally{},
	}
}

// Log writes e. Its method value is the Audit function of identity.Config.
func (a *Audit) Log(e identity.Event) {
	a.mu.Lock()
	ok := a.admit(e)
	a.mu.Unlock()
	if ok {
		a.write(e, "account "+string(e.Kind)+": "+a.text(e))
	}
}

func (a *Audit) write(e identity.Event, msg string, attrs ...any) {
	attrs = append(attrs, "event", string(e.Kind))
	for _, kv := range [][2]string{{"subject", e.Subject}, {"actor", e.Actor}, {"source", e.Source}, {"detail", e.Detail}} {
		if kv[1] != "" {
			attrs = append(attrs, kv[0], kv[1])
		}
	}
	level := slog.LevelInfo
	if e.Kind == identity.EventLoginFailed {
		level = slog.LevelWarn
	}
	a.log.Log(context.Background(), level, msg, attrs...)
}

// text says who did what from where. Names are quoted: an account may have
// one with spaces, which would read like the rest of the message.
func (a *Audit) text(e identity.Event) string {
	var s []string
	add := func(f string, v string) { s = append(s, fmt.Sprintf(f, v)) }
	failed := e.Kind == identity.EventLoginFailed
	switch {
	case failed && !a.known(e.Subject):
		s = append(s, "unknown user")
	case e.Subject != "":
		add("%q", e.Subject)
	}
	switch {
	case e.Actor != "" && e.Actor != e.Subject:
		add("by %q", e.Actor)
	case e.Actor == "" && e.Kind != identity.EventLogin && !failed:
		s = append(s, "by the console")
	}
	if e.Source != "" {
		add("from %s", e.Source)
	}
	if e.Detail != "" && (!failed || a.known(e.Subject)) {
		add("(%s)", e.Detail)
	}
	return strings.Join(s, " ")
}

// admit reports whether e is written now, or else counts it. a.mu must be
// held.
func (a *Audit) admit(e identity.Event) bool {
	now := a.now()
	source := identity.SourceKey(e.Source)
	switch {
	case e.Kind == identity.EventLoginFailed:
		source = cmp.Or(source, e.Subject)
		maps.DeleteFunc(a.failed, func(_ string, until time.Time) bool { return !until.After(now) })
		wait := a.failures.wait(now)
		if until, ok := a.failed[source]; ok {
			wait = max(wait, until.Sub(now))
		}
		if wait > 0 {
			a.count(a.failures, e, wait)
			return false
		}
		a.failures.pay(now)
		a.failed[source] = now.Add(FailureWindow)
		return true
	case e.Kind == identity.EventLogin, e.Kind == identity.EventSessionEnded,
		e.Kind == identity.EventPasswordChanged && e.Actor == e.Subject:
		t := a.repeat(repeatKey{e.Kind, e.Actor, e.Subject}, now)
		if t == nil {
			return true
		}
		first := e.Kind == identity.EventLogin && t.first(source, now)
		wait := t.wait(now)
		if wait <= 0 {
			t.pay(now)
		} else if !first {
			a.count(t, e, wait)
			return false
		}
	}
	return true
}

// repeat returns the tally of k, or nil if there is no room for it. a.mu must
// be held.
func (a *Audit) repeat(k repeatKey, now time.Time) *tally {
	if t := a.repeats[k]; t != nil {
		return t
	}
	if len(a.repeats) >= maxRepeats {
		maps.DeleteFunc(a.repeats, func(_ repeatKey, t *tally) bool {
			t.forget(now)
			return t.count == 0 && !t.paid.After(now) && len(t.sources) == 0
		})
		if len(a.repeats) >= maxRepeats {
			return nil
		}
	}
	t := &tally{burst: RepeatBurst, interval: RepeatEvery, sources: map[string]time.Time{}}
	a.repeats[k] = t
	return t
}

// wait returns how long it is until a record may be written.
func (t *tally) wait(now time.Time) time.Duration {
	return t.paid.Sub(now.Add(time.Duration(t.burst-1) * t.interval))
}

func (t *tally) pay(now time.Time) {
	if t.paid.Before(now) {
		t.paid = now
	}
	t.paid = t.paid.Add(t.interval)
}

func (t *tally) forget(now time.Time) {
	maps.DeleteFunc(t.sources, func(_ string, seen time.Time) bool { return now.Sub(seen) >= SourceMemory })
}

// first reports whether source is a new one, if there is room to remember it.
func (t *tally) first(source string, now time.Time) bool {
	t.forget(now)
	_, seen := t.sources[source]
	if !seen && len(t.sources) >= maxSources {
		return false
	}
	t.sources[source] = now
	return !seen
}

// count adds e to t, which is written after wait. a.mu must be held.
func (a *Audit) count(t *tally, e identity.Event, wait time.Duration) {
	if t.count == 0 {
		t.several = false
		time.AfterFunc(wait, func() { a.summary(t) })
	} else if e.Source != t.last.Source || e.Subject != t.last.Subject {
		t.several = true
	}
	t.count++
	t.last = e
}

// summary writes how many events were counted.
func (a *Audit) summary(t *tally) {
	a.mu.Lock()
	n, e, several := t.count, t.last, t.several
	t.count = 0
	t.pay(a.now())
	a.mu.Unlock()
	e.Detail = ""
	msg := "account " + string(e.Kind) + ": " + strconv.Itoa(n) + " more, "
	if several {
		msg += "the last "
	}
	a.write(e, msg+a.text(e), "count", n)
}
