// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package accountstore

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/core/telemetry"
)

// earlier are the records in the logbook before a flood, for each group.
var earlier = []string{"system", "failed", "logins", "changes"}

// flood sends the events of attack in every step for the time d, to a logbook
// that is full: each group has as much as it is sure of. It returns after what
// time none of the earlier records of a group were left.
func flood(d, step time.Duration, attack func(log func(identity.Event), i int)) map[string]time.Duration {
	const share = redfishbmc.DefaultLogbookSize / 4
	book := redfishbmc.NewLogbook(0)
	a := bookAudit(book, func(name string) bool { return name != "nobody" })
	for i := range share {
		for _, e := range []identity.Event{
			{Kind: identity.EventLoginFailed, Subject: "failed", Source: "192.0.2.1"},
			{Kind: identity.EventLogin, Subject: "logins", Source: "192.0.2.1"},
			{Kind: identity.EventPasswordChanged, Subject: "changes", Actor: "root", Source: "192.0.2.1"},
		} {
			a.write(e, fmt.Sprint(e.Subject, " ", i))
		}
		_ = book.Append(telemetry.Entry{Level: slog.LevelInfo, Message: "system"})
	}
	gone := map[string]time.Duration{}
	began := time.Now()
	for i := 0; time.Since(began) < d; i++ {
		attack(a.Log, i)
		time.Sleep(step)
		if i%10 != 0 {
			continue
		}
		left := map[string]bool{}
		for _, e := range book.Entries() {
			what, _, _ := strings.Cut(e.Message, " ")
			left[what] = true
		}
		for _, g := range earlier {
			if _, ok := gone[g]; !ok && !left[g] {
				gone[g] = time.Since(began)
			}
		}
	}
	return gone
}

// withoutAccount guesses at a password from n addresses.
func withoutAccount(n int) func(func(identity.Event), int) {
	return func(log func(identity.Event), i int) {
		log(failed(fmt.Sprintf("10.0.0.%d", i%n), fmt.Sprint("guess", i%7)))
	}
}

// withAccount logs a valid account in from n addresses, each of which also
// ends its oldest session.
func withAccount(n int) func(func(identity.Event), int) {
	return func(log func(identity.Event), i int) {
		source := fmt.Sprintf("10.0.0.%d", i%n)
		log(identity.Event{Kind: identity.EventLogin, Subject: "low", Source: source})
		log(identity.Event{Kind: identity.EventSessionEnded, Subject: "low", Actor: "low", Source: source})
	}
}

// ownPassword changes the password of a valid account over and over.
func ownPassword(log func(identity.Event), _ int) {
	log(identity.Event{Kind: identity.EventPasswordChanged, Subject: "low", Actor: "low", Source: "10.0.0.1"})
}

// TestFloodsLeaveTheLogbook checks how long the earlier records stay when
// someone causes new ones all the time: those of their own group for at least
// the time given, and all others.
func TestFloodsLeaveTheLogbook(t *testing.T) {
	const day = 24 * time.Hour
	for _, tt := range []struct {
		name   string
		attack func(func(identity.Event), int)
		own    string
		least  time.Duration
	}{
		{"no account, 1 address", withoutAccount(1), "failed", 3 * time.Hour},
		{"no account, 8 addresses", withoutAccount(8), "failed", 3 * time.Hour},
		{"no account, 32 addresses", withoutAccount(32), "failed", 3 * time.Hour},
		{"no account, 253 addresses", withoutAccount(253), "failed", 3 * time.Hour},
		{"account, 1 address", withAccount(1), "logins", 5 * time.Hour},
		{"account, 8 addresses", withAccount(8), "logins", 5 * time.Hour},
		{"account, 32 addresses", withAccount(32), "logins", 5 * time.Hour},
		{"account, 253 addresses", withAccount(253), "logins", 5 * time.Hour},
		{"own password", ownPassword, "logins", 12 * time.Hour},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				gone := flood(day, time.Second, tt.attack)
				t.Log(gone)
				for _, g := range earlier {
					after, isGone := gone[g]
					if g == tt.own && isGone && after < tt.least || g != tt.own && isGone {
						t.Errorf("the earlier records of %s were gone after %v", g, after)
					}
				}
			})
		})
	}
}
