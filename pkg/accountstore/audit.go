// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package accountstore

import (
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"time"

	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/core/telemetry/keys"
)

// Audit limits.
const (
	// FailureWindow is how long after a logged failed login the next ones
	// from the same source are only counted. A source is what the store counts
	// failed logins by: an address, or the /64 of an IPv6 one.
	FailureWindow = 30 * time.Second
	// maxQuiet bounds the sources that are being counted.
	maxQuiet = 256

	// RepeatBurst logins, or ends of sessions, that are alike are written one
	// by one. After that they are counted, and RepeatEvery apart one record
	// tells how many there were.
	RepeatBurst = 4
	RepeatEvery = 15 * time.Minute
	// maxRepeats bounds what is being counted. What there is no room for is
	// counted together.
	maxRepeats = 256
)

// Audit writes the events of an identity.Store to the log, which is the
// logbook of the device. A flood of failed logins would push everything else
// out of a small logbook, so only the first failure of a source is written in
// each FailureWindow, with the count of those that came before it. One valid
// account could do the same by logging in over and over, which also ends its
// oldest session each time: these are counted as RepeatBurst says. Every
// other event, such as a change of an account, is written as it is.
type Audit struct {
	log *slog.Logger
	now func() time.Time

	mu    sync.Mutex
	quiet map[string]*quiet
	// over counts the failures dropped because maxQuiet sources were being
	// counted already.
	over    int
	repeats map[repeatKey]*repeat
}

// repeatKey is what logins or ends of sessions have in common that are
// counted together. The detail is not part of it: it names the session.
type repeatKey struct {
	kind                   identity.EventKind
	actor, subject, source string
}

// repeat allows RepeatBurst records at once and one more every RepeatEvery.
type repeat struct {
	paid  time.Time // until when the records written so far use that up
	count int       // events since the last record; a timer writes them if not 0
}

type quiet struct {
	logged     time.Time
	suppressed int
}

// NewAudit returns an Audit that writes to the default logger as the
// identity component.
func NewAudit() *Audit {
	return &Audit{
		log:   slog.With(slog.String(keys.Component, "identity")),
		now:   time.Now,
		quiet: make(map[string]*quiet),

		repeats: make(map[repeatKey]*repeat),
	}
}

// Log writes e. Its method value is the Audit function of identity.Config.
func (a *Audit) Log(e identity.Event) {
	attrs := []any{"event", string(e.Kind), "subject", e.Subject}
	for _, kv := range [][2]string{{"actor", e.Actor}, {"source", e.Source}, {"detail", e.Detail}} {
		if kv[1] != "" {
			attrs = append(attrs, kv[0], kv[1])
		}
	}
	if (e.Kind == identity.EventLogin || e.Kind == identity.EventSessionEnded) && a.repeated(e) {
		return
	}
	if e.Kind != identity.EventLoginFailed {
		a.log.Info("account "+string(e.Kind), attrs...)
		return
	}
	n, ok := a.coalesce(e)
	if !ok {
		return
	}
	if n > 0 {
		attrs = append(attrs, "suppressed", n)
	}
	a.log.Warn("account "+string(e.Kind), attrs...)
}

// coalesce decides whether the failed login e is written, and how many
// others from its source were not since the last one that was.
func (a *Audit) coalesce(e identity.Event) (suppressed int, write bool) {
	key := identity.SourceKey(e.Source)
	if key == "" {
		key = e.Subject
	}
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	q := a.quiet[key]
	if q == nil {
		if len(a.quiet) >= maxQuiet {
			a.prune(now)
		}
		if len(a.quiet) >= maxQuiet {
			a.over++
			return 0, false
		}
		q = &quiet{}
		a.quiet[key] = q
	}
	if !q.logged.IsZero() && now.Sub(q.logged) < FailureWindow {
		q.suppressed++
		return 0, false
	}
	n := q.suppressed + a.over
	q.logged, q.suppressed, a.over = now, 0, 0
	return n, true
}

// prune forgets the sources whose window has passed. The failures counted for
// them are reported with the next failure that is written, whoever it is.
func (a *Audit) prune(now time.Time) {
	for k, q := range a.quiet {
		if now.Sub(q.logged) >= FailureWindow {
			a.over += q.suppressed
			delete(a.quiet, k)
		}
	}
}

// repeated reports whether e is only counted, as there were too many like it.
func (a *Audit) repeated(e identity.Event) bool {
	k := repeatKey{e.Kind, e.Actor, e.Subject, identity.SourceKey(e.Source)}
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	r := a.repeats[k]
	if r == nil && len(a.repeats) >= maxRepeats {
		maps.DeleteFunc(a.repeats, func(_ repeatKey, r *repeat) bool { return r.count == 0 && !r.paid.After(now) })
		if len(a.repeats) >= maxRepeats {
			k = repeatKey{kind: e.Kind}
			r = a.repeats[k]
		}
	}
	if r == nil {
		r = &repeat{}
		a.repeats[k] = r
	}
	if r.count > 0 {
		r.count++
		return true
	}
	wait := r.paid.Sub(now.Add((RepeatBurst - 1) * RepeatEvery))
	if wait <= 0 {
		r.pay(now)
		return false
	}
	r.count = 1
	time.AfterFunc(wait, func() { a.logRepeats(k, r) })
	return true
}

func (r *repeat) pay(now time.Time) {
	if r.paid.Before(now) {
		r.paid = now
	}
	r.paid = r.paid.Add(RepeatEvery)
}

// logRepeats writes how many events were counted for k. The number is in the
// message, as the logbook keeps nothing else.
func (a *Audit) logRepeats(k repeatKey, r *repeat) {
	a.mu.Lock()
	n := r.count
	r.count = 0
	r.pay(a.now())
	a.mu.Unlock()
	attrs := []any{"event", string(k.kind), "count", n}
	for _, kv := range [][2]string{{"subject", k.subject}, {"actor", k.actor}, {"source", k.source}} {
		if kv[1] != "" {
			attrs = append(attrs, kv[0], kv[1])
		}
	}
	a.log.Info(fmt.Sprintf("account %s, %d more", k.kind, n), attrs...)
}
