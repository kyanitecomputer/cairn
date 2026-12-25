// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package accountstore

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/core/identity"
)

// logBuffer is a bytes.Buffer that timers may write to.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *logBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func newTestAudit(t *testing.T) (*Audit, *logBuffer, *time.Time) {
	t.Helper()
	var buf logBuffer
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

func lines(buf *logBuffer) []string {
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
	for range 50 {
		a.Log(identity.Event{Kind: identity.EventPasswordChanged, Actor: "admin", Subject: "op"})
	}
	if got := lines(buf); len(got) != 50 {
		t.Errorf("%d lines for 50 events", len(got))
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

// TestRepeatsAreCounted logs the same login 10 times: four are written, and
// the number of the others follows although nothing else happens.
func TestRepeatsAreCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, buf, _ := newTestAudit(t)
		a.now = time.Now
		login := identity.Event{Kind: identity.EventLogin, Subject: "op"}
		for i := range 10 {
			login.Source = fmt.Sprintf("2001:db8::%d", i+1)
			a.Log(login)
		}
		other := login
		other.Source = "192.0.2.1"
		a.Log(other)
		if got := lines(buf); len(got) != RepeatBurst+1 {
			t.Errorf("%d lines at once:\n%s", len(got), buf)
		}
		buf.Reset()
		time.Sleep(RepeatEvery)
		synctest.Wait()
		if got := lines(buf); len(got) != 1 || !strings.Contains(got[0], `msg="account login, 6 more"`) || !strings.Contains(got[0], "subject=op") {
			t.Errorf("at the end: %q", got)
		}
		buf.Reset()
		time.Sleep(RepeatBurst * RepeatEvery)
		for range RepeatBurst {
			a.Log(login)
		}
		if got := lines(buf); len(got) != RepeatBurst {
			t.Errorf("%d lines for %d logins an hour later", len(got), RepeatBurst)
		}
	})
}

func TestRepeatsAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, buf, _ := newTestAudit(t)
		a.now = time.Now
		login := func(i int) {
			a.Log(identity.Event{Kind: identity.EventLogin, Subject: "op", Source: fmt.Sprintf("10.0.%d.%d", i/256, i%256)})
		}
		for i := range 1000 {
			login(i)
		}
		if got := len(lines(buf)); got != maxRepeats+RepeatBurst || len(a.repeats) != maxRepeats+1 {
			t.Errorf("%d lines, %d sources counted", got, len(a.repeats))
		}
		buf.Reset()
		time.Sleep(RepeatEvery)
		synctest.Wait()
		if want := fmt.Sprintf("login, %d more", 1000-maxRepeats-RepeatBurst); !strings.Contains(buf.String(), want) {
			t.Errorf("log %q, want %q", buf, want)
		}
		time.Sleep(RepeatBurst * RepeatEvery)
		login(5000)
		if len(a.repeats) != 1 {
			t.Errorf("%d sources are still counted", len(a.repeats))
		}
	})
}
