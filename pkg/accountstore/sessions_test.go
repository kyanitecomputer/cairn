// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package accountstore

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/core/session"
	"src.kyanite.computer/core/telemetry"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/redfish/auth"
	"src.kyanite.computer/redfish/auth/authtest"
)

func TestSessions(t *testing.T) {
	authtest.RunSessions(t, func(t *testing.T) *auth.Service {
		s, _ := newStore(t)
		table, err := session.New(session.Config{Accounts: s.id})
		if err != nil {
			t.Fatal(err)
		}
		svc := auth.New(s)
		svc.Sessions = Sessions{Table: table}
		return svc
	})
}

// journal writes what is logged to a logbook, as the telemetry logger does.
type journal struct {
	*redfishbmc.Logbook
	attrs []slog.Attr
}

func (journal) Enabled(context.Context, slog.Level) bool { return true }
func (j journal) Handle(_ context.Context, r slog.Record) error {
	attrs := slices.Clone(j.attrs)
	r.Attrs(func(a slog.Attr) bool { attrs = append(attrs, a); return true })
	return j.Append(telemetry.Entry{Time: r.Time, Level: r.Level, Message: r.Message, Attrs: attrs})
}
func (j journal) WithAttrs(attrs []slog.Attr) slog.Handler { return journal{j.Logbook, attrs} }
func (j journal) WithGroup(string) slog.Handler            { return j }

// bookAudit returns an Audit that writes to the logbook.
func bookAudit(book *redfishbmc.Logbook, known func(string) bool) *Audit {
	a := NewAudit(known)
	a.log = slog.New(journal{Logbook: book}).With(slog.String(keys.Component, "identity"))
	return a
}

// quickHasher hashes in no time, for tests with many logins.
type quickHasher struct{ identity.Hasher }

func (quickHasher) Hash(p string) (string, error)             { return "h:" + p, nil }
func (quickHasher) Verify(h, p string) bool                   { return h == "h:"+p }
func (quickHasher) Fake() string                              { return "none" }
func (quickHasher) Cost() (int, error)                        { return 1, nil }
func (quickHasher) Inspect(string) (work int, stale, ok bool) { return 1, false, true }
func (quickHasher) Pad(int)                                   {}

// TestLoginLoopLeavesTheLogbook logs one account in for a day at different
// paces, which displaces a session of its own each time. What was logged
// before stays in the logbook, and what is logged meanwhile gets there.
func TestLoginLoopLeavesTheLogbook(t *testing.T) {
	for _, pace := range []time.Duration{3 * time.Second, 31 * time.Second, 10 * time.Minute, RepeatEvery} {
		t.Run(pace.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				book := redfishbmc.NewLogbook(0)
				audit := bookAudit(book, func(name string) bool { return name != "nobody" })
				cfg := identity.DefaultConfig()
				cfg.Storage, cfg.Hasher, cfg.Audit = &identity.Memory{}, quickHasher{}, audit.Log
				id, err := identity.New(cfg)
				if err != nil {
					t.Fatal(err)
				}
				table, err := session.New(session.Config{Accounts: id, Audit: audit.Log})
				if err != nil {
					t.Fatal(err)
				}
				svc := auth.New(New(id, audit.Log))
				svc.Sessions = Sessions{Table: table}
				mux := http.NewServeMux()
				svc.Register(mux)
				h := svc.Handler(mux)
				login := func(user, password string) int {
					r := httptest.NewRequest(http.MethodPost, auth.SessionsURI, strings.NewReader(`{"UserName":"`+user+`","Password":"`+password+`"}`))
					w := httptest.NewRecorder()
					h.ServeHTTP(w, r)
					return w.Code
				}
				create := func(name string, role identity.Role) {
					if _, err := id.Create(identity.NewAccount{Name: name, Password: pwOp, Role: role}, identity.Actor{}); err != nil {
						t.Fatal(err)
					}
				}
				create("admin", identity.Administrator)
				create("low", identity.ReadOnly)
				if code := login("admin", pwOther); code != http.StatusUnauthorized {
					t.Fatalf("wrong password: status %d", code)
				}
				began := time.Now()
				for i := 0; time.Since(began) < 24*time.Hour; i++ {
					time.Sleep(pace)
					if code := login("low", pwOp); code != http.StatusCreated {
						t.Fatalf("login: status %d", code)
					}
					if i == 1000 || i == 20 {
						create(fmt.Sprint("new", i), identity.ReadOnly)
					}
				}
				time.Sleep(RepeatEvery)
				synctest.Wait()
				count := map[string]int{}
				for _, e := range book.Entries() {
					what, _, _ := strings.Cut(e.Message, ":")
					count[what]++
				}
				if count["account account-created"] < 3 || count["account login-failed"] != 1 {
					t.Errorf("the logbook has %v", count)
				}
				if pace < time.Minute && count["account session-ended"] < RepeatBurst {
					t.Errorf("displaced sessions are not in the logbook: %v", count)
				}
			})
		})
	}
}

// TestParallelBasicOverHTTP sends 8 requests at once, as some clients do, and
// again each time the remembered password has expired. A wrong password that
// is checked at the same time changes nothing for them.
func TestParallelBasicOverHTTP(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newBasic(t)
		svc := auth.New(f.Store)
		mux := http.NewServeMux()
		svc.Register(mux)
		h := Basic(svc.Handler(mux))
		get := func(password string) int {
			r := httptest.NewRequest(http.MethodGet, auth.AccountServiceURI, nil)
			r.SetBasicAuth("op", password)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w.Code
		}
		for round := range 3 {
			began := time.Now()
			n := f.checksOf(func() {
				var wg sync.WaitGroup
				wg.Go(func() {
					if code := get(pwOther); code != http.StatusUnauthorized {
						t.Errorf("round %d, wrong password: status %d", round, code)
					}
				})
				synctest.Wait()
				for range 8 {
					wg.Go(func() {
						if code := get(pwOp); code != http.StatusOK {
							t.Errorf("round %d: status %d, want 200", round, code)
						}
					})
				}
				wg.Wait()
			})
			if took := time.Since(began); n != 2 || took != checkTime {
				t.Errorf("round %d: %d checks in %v, want 2 in %v", round, n, took, checkTime)
			}
			time.Sleep(BasicLifetime)
		}
	})
}
