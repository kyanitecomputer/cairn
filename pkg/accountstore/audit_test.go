// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package accountstore

import (
	"bytes"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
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

// newTestAudit returns an Audit that writes lines without the time to the
// buffer. It is for a synctest bubble, whose clock it uses.
func newTestAudit() (*Audit, *logBuffer) {
	var buf logBuffer
	a := NewAudit(func(name string) bool { return name != "nobody" })
	a.log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{ReplaceAttr: func(_ []string, at slog.Attr) slog.Attr {
		if at.Key != slog.MessageKey {
			return slog.Attr{}
		}
		return at
	}}))
	return a, &buf
}

// lines returns the messages in the buffer and empties it.
func lines(t *testing.T, buf *logBuffer) []string {
	t.Helper()
	synctest.Wait()
	s := strings.TrimSpace(buf.String())
	buf.Reset()
	if s == "" {
		return nil
	}
	out := strings.Split(s, "\n")
	for i, l := range out {
		msg, err := strconv.Unquote(strings.TrimPrefix(l, "msg="))
		if err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		out[i] = msg
	}
	return out
}

func want(t *testing.T, buf *logBuffer, want ...string) {
	t.Helper()
	if got := lines(t, buf); !slices.Equal(got, want) {
		t.Errorf("the log has\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func failed(source, subject string) identity.Event {
	return identity.Event{Kind: identity.EventLoginFailed, Source: source, Subject: subject, Detail: identity.ReasonPassword}
}

func TestMessages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tt := range []struct {
			e    identity.Event
			want string
		}{
			{identity.Event{Kind: identity.EventLogin, Subject: "op", Source: "192.0.2.1"}, `account login: "op" from 192.0.2.1`},
			{identity.Event{Kind: identity.EventLogin, Subject: `x" from 192.0.2.9`, Source: "192.0.2.1"}, `account login: "x\" from 192.0.2.9" from 192.0.2.1`},
			{failed("2001:db8::1", "root"), `account login-failed: "root" from 2001:db8::1 (wrong password)`},
			{failed("192.0.2.2", "nobody"), `account login-failed: unknown user from 192.0.2.2`},
			{failed("", "root"), `account login-failed: "root" (wrong password)`},
			{identity.Event{Kind: identity.EventAccountCreated, Subject: "op", Detail: "role=Operator"}, `account account-created: "op" by the console (role=Operator)`},
			{identity.Event{Kind: identity.EventPasswordChanged, Actor: "root", Subject: "op", Source: "192.0.2.1"}, `account password-changed: "op" by "root" from 192.0.2.1`},
			{identity.Event{Kind: identity.EventPasswordChanged, Actor: "op", Subject: "op", Source: "192.0.2.1"}, `account password-changed: "op" from 192.0.2.1`},
			{identity.Event{Kind: identity.EventPolicyChanged, Actor: "root", Source: "192.0.2.1"}, `account policy-changed: by "root" from 192.0.2.1`},
		} {
			a, buf := newTestAudit()
			a.Log(tt.e)
			want(t, buf, tt.want)
		}
	})
}

func TestFailuresOfOneSourceAreCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, buf := newTestAudit()
		for i := range 1000 {
			a.Log(failed(fmt.Sprintf("2001:db8:1:2::%x", i), "root"))
		}
		a.Log(failed("192.0.2.2", "root"))
		want(t, buf, `account login-failed: "root" from 2001:db8:1:2::0 (wrong password)`, `account login-failed: "root" from 192.0.2.2 (wrong password)`)
		time.Sleep(FailureWindow)
		want(t, buf, `account login-failed: 999 more, the last "root" from 2001:db8:1:2::3e7`)
		a.Log(failed("192.0.2.2", "nobody"))
		a.Log(failed("192.0.2.2", "nobody"))
		want(t, buf, `account login-failed: unknown user from 192.0.2.2`)
		time.Sleep(FailureWindow)
		want(t, buf, `account login-failed: 1 more, unknown user from 192.0.2.2`)
		time.Sleep(time.Hour)
		want(t, buf)
	})
}

func TestFailuresOfManySourcesAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, buf := newTestAudit()
		n := 0
		flood := func() {
			for i := range 1000 {
				a.Log(failed(fmt.Sprintf("10.0.%d.%d", i/256, i%256), "root"))
				n++
			}
		}
		flood()
		if got := lines(t, buf); len(got) != FailureBurst {
			t.Errorf("%d lines at once, want %d", len(got), FailureBurst)
		}
		if len(a.failed) > FailureBurst {
			t.Errorf("%d sources are remembered", len(a.failed))
		}
		for range 119 {
			time.Sleep(30 * time.Second)
			flood()
		}
		time.Sleep(2 * FailureEvery) // the last count may wait for two records
		got := lines(t, buf)
		if most := int(time.Hour/FailureEvery) + 2; len(got) > most {
			t.Errorf("%d lines in an hour, want at most %d", len(got), most)
		}
		counted := FailureBurst
		for _, l := range got {
			var more int
			if _, err := fmt.Sscanf(l, "account login-failed: %d more", &more); err != nil {
				more = 1
			}
			counted += more
		}
		if counted != n {
			t.Errorf("the log tells of %d failed logins, there were %d", counted, n)
		}
	})
}

// TestRepeatsAreCounted logs the same login 10 times: four are written, and
// the number of the others follows although nothing else happens.
func TestRepeatsAreCounted(t *testing.T) {
	for _, e := range []identity.Event{
		{Kind: identity.EventLogin, Subject: "op"},
		{Kind: identity.EventSessionEnded, Actor: "op", Subject: "op"},
		{Kind: identity.EventPasswordChanged, Actor: "op", Subject: "op"},
	} {
		synctest.Test(t, func(t *testing.T) {
			a, buf := newTestAudit()
			for i := range 10 {
				e.Source = fmt.Sprintf("2001:db8::%d", i+1)
				a.Log(e)
			}
			if got := lines(t, buf); len(got) != RepeatBurst {
				t.Errorf("at once: %q", got)
			}
			time.Sleep(RepeatEvery)
			want(t, buf, fmt.Sprintf(`account %s: 6 more, the last "op" from 2001:db8::10`, e.Kind))
			time.Sleep(RepeatBurst * RepeatEvery)
			for range RepeatBurst {
				a.Log(e)
			}
			if got := lines(t, buf); len(got) != RepeatBurst {
				t.Errorf("%d lines for %d an hour later", len(got), RepeatBurst)
			}
		})
	}
}

// TestLoginsKeepTheirName logs one account in from 1000 addresses. The logins
// of another one are written as always, and none is counted without a name.
func TestLoginsKeepTheirName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, buf := newTestAudit()
		login := func(name string, i int) {
			a.Log(identity.Event{Kind: identity.EventLogin, Subject: name, Source: fmt.Sprintf("10.0.%d.%d", i/256, i%256)})
		}
		for i := range 1000 {
			login("op", i)
		}
		if got := lines(t, buf); len(got) != maxSources {
			t.Errorf("%d lines, want one for each of %d addresses", len(got), maxSources)
		}
		login("root", 7)
		want(t, buf, `account login: "root" from 10.0.0.7`)
		time.Sleep(4 * time.Hour)
		want(t, buf, fmt.Sprintf(`account login: %d more, the last "op" from 10.0.3.231`, 1000-maxSources))
		login("op", 2000)
		want(t, buf, `account login: "op" from 10.0.7.208`)
	})
}

// TestNewAddressIsWritten logs in from one address over and over, and then
// once from another.
func TestNewAddressIsWritten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, buf := newTestAudit()
		login := identity.Event{Kind: identity.EventLogin, Subject: "op", Source: "192.0.2.1"}
		for range 100 {
			a.Log(login)
		}
		lines(t, buf)
		other := login
		other.Source = "192.0.2.2"
		a.Log(other)
		a.Log(other)
		want(t, buf, `account login: "op" from 192.0.2.2`)
		time.Sleep(RepeatEvery)
		want(t, buf, `account login: 97 more, the last "op" from 192.0.2.2`)
	})
}

// TestOnlyLoginsNameNewAddresses changes a password from many addresses: the
// logins from there are in the log already.
func TestOnlyLoginsNameNewAddresses(t *testing.T) {
	for _, kind := range []identity.EventKind{identity.EventPasswordChanged, identity.EventSessionEnded} {
		synctest.Test(t, func(t *testing.T) {
			a, buf := newTestAudit()
			for i := range 2 * RepeatBurst {
				a.Log(identity.Event{Kind: kind, Actor: "op", Subject: "op", Source: fmt.Sprintf("192.0.2.%d", i)})
			}
			if got := lines(t, buf); len(got) != RepeatBurst {
				t.Errorf("%s: %d lines at once, want %d", kind, len(got), RepeatBurst)
			}
		})
	}
}

func TestChangesByOthersAreAlwaysWritten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, buf := newTestAudit()
		for _, by := range []string{"root", ""} {
			for range 50 {
				a.Log(identity.Event{Kind: identity.EventPasswordChanged, Actor: by, Subject: "op"})
			}
		}
		if got := lines(t, buf); len(got) != 100 {
			t.Errorf("%d lines for 100 events", len(got))
		}
	})
}

func TestRepeatsAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, buf := newTestAudit()
		login := func(i int) {
			a.Log(identity.Event{Kind: identity.EventLogin, Subject: fmt.Sprint("user", i), Source: "192.0.2.1"})
		}
		for i := range 2 * maxRepeats {
			login(i)
		}
		if got := lines(t, buf); len(got) != 2*maxRepeats || len(a.repeats) != maxRepeats {
			t.Errorf("%d lines, %d accounts counted", len(got), len(a.repeats))
		}
		time.Sleep(SourceMemory)
		login(5000)
		if len(a.repeats) != 1 {
			t.Errorf("%d accounts are still counted", len(a.repeats))
		}
	})
}
