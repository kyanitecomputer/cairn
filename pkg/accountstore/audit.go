// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package accountstore

import (
	"log/slog"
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
)

// Audit writes the events of an identity.Store to the log, which is the
// logbook of the device. A flood of failed logins would push everything else
// out of a small logbook, so only the first failure of a source is written in
// each FailureWindow, with the count of those that came before it. Every other
// event is written as it is.
type Audit struct {
	log *slog.Logger
	now func() time.Time

	mu    sync.Mutex
	quiet map[string]*quiet
	// over counts the failures dropped because maxQuiet sources were being
	// counted already.
	over int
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
