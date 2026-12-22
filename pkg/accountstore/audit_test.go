// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package accountstore

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"src.kyanite.computer/core/identity"
)

func newTestAudit(t *testing.T) (*Audit, *bytes.Buffer, *time.Time) {
	t.Helper()
	var buf bytes.Buffer
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	a := NewAudit()
	a.log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{ReplaceAttr: func(_ []string, at slog.Attr) slog.Attr {
		if at.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return at
	}}))
	a.now = func() time.Time { return now }
	return a, &buf, &now
}

func failed(source, subject string) identity.Event {
	return identity.Event{Kind: identity.EventLoginFailed, Source: source, Subject: subject, Detail: identity.ReasonPassword}
}

func lines(buf *bytes.Buffer) []string {
	s := strings.TrimSpace(buf.String())
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func TestFailuresAreCoalescedPerSource(t *testing.T) {
	a, buf, now := newTestAudit(t)
	for range 5 {
		a.Log(failed("192.0.2.1", "admin"))
	}
	a.Log(failed("192.0.2.2", "admin"))
	if got := lines(buf); len(got) != 2 {
		t.Fatalf("%d lines for 6 failures of 2 sources, want 2:\n%s", len(got), buf)
	}
	buf.Reset()
	*now = now.Add(FailureWindow)
	a.Log(failed("192.0.2.1", "root"))
	got := lines(buf)
	if len(got) != 1 || !strings.Contains(got[0], "suppressed=4") || !strings.Contains(got[0], "subject=root") {
		t.Errorf("the next failure of a source after the window: %q, want one line that says 4 were suppressed", got)
	}
	buf.Reset()
	*now = now.Add(FailureWindow)
	a.Log(failed("192.0.2.1", "root"))
	if got := lines(buf); len(got) != 1 || strings.Contains(got[0], "suppressed") {
		t.Errorf("nothing was suppressed: %q", got)
	}
}

func TestOtherEventsAreNotCoalesced(t *testing.T) {
	a, buf, _ := newTestAudit(t)
	for range 3 {
		a.Log(identity.Event{Kind: identity.EventLogin, Subject: "admin", Source: "192.0.2.1"})
		a.Log(identity.Event{Kind: identity.EventPasswordChanged, Actor: "admin", Subject: "op"})
	}
	if got := lines(buf); len(got) != 6 {
		t.Errorf("%d lines for 6 events, want 6", len(got))
	}
	if !strings.Contains(buf.String(), "event=password-changed") || !strings.Contains(buf.String(), "actor=admin") {
		t.Errorf("the line lacks the event or the actor:\n%s", buf)
	}
}

func TestFailuresWithoutSourceCoalesceByName(t *testing.T) {
	a, buf, _ := newTestAudit(t)
	for range 3 {
		a.Log(failed("", "admin"))
	}
	a.Log(failed("", "root"))
	if got := lines(buf); len(got) != 2 {
		t.Errorf("%d lines, want 2", len(got))
	}
}

func TestFailuresOfOneNetworkAreCoalesced(t *testing.T) {
	a, buf, _ := newTestAudit(t)
	for i := range 1000 {
		a.Log(failed(fmt.Sprintf("2001:db8:1:2::%x", i), "admin"))
	}
	a.Log(failed("2001:db8:1:3::1", "admin"))
	if got := lines(buf); len(got) != 2 {
		t.Errorf("%d lines for failures from 2 networks, want 2", len(got))
	}
}

func TestManySourcesAreBounded(t *testing.T) {
	a, buf, now := newTestAudit(t)
	for i := range 2 * maxQuiet {
		a.Log(failed(fmt.Sprintf("10.0.%d.%d", i/256, i%256), "admin"))
	}
	if got := lines(buf); len(got) != maxQuiet {
		t.Errorf("%d lines from %d sources, want %d", len(got), 2*maxQuiet, maxQuiet)
	}
	if len(a.quiet) > maxQuiet {
		t.Errorf("%d sources tracked", len(a.quiet))
	}
	buf.Reset()
	*now = now.Add(FailureWindow)
	a.Log(failed("203.0.113.1", "admin"))
	got := lines(buf)
	if len(got) != 1 || !strings.Contains(got[0], fmt.Sprintf("suppressed=%d", maxQuiet)) {
		t.Errorf("after the window: %q, want the %d dropped failures counted", got, maxQuiet)
	}
}
