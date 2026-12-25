// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package accountstore

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/core/passhash"
	"src.kyanite.computer/redfish/auth"
)

const (
	pwOp    = "correct horse battery"
	pwOther = "another long password"
	// checkTime is how long the hasher of the tests takes, as on the board.
	checkTime = 2 * time.Second
)

// slowHasher takes checkTime for a check and counts them.
type slowHasher struct {
	identity.Hasher
	checks atomic.Int32
}

func (h *slowHasher) Verify(hash, password string) bool {
	h.checks.Add(1)
	time.Sleep(checkTime)
	return h.Hasher.Verify(hash, password)
}

// basicFixture is a Store with the accounts admin and op, and what it did.
type basicFixture struct {
	Store
	hash   *slowHasher
	mu     sync.Mutex
	events map[identity.EventKind]int
	// onLogin, if not nil, is called once in the audit of the next login.
	onLogin func()
}

func newBasic(t *testing.T) *basicFixture {
	t.Helper()
	h, err := passhash.New(passhash.Config{Time: 1, MemoryKiB: 64})
	if err != nil {
		t.Fatal(err)
	}
	f := &basicFixture{hash: &slowHasher{Hasher: h}, events: map[identity.EventKind]int{}}
	cfg := identity.DefaultConfig()
	cfg.Storage, cfg.Hasher = &identity.Memory{}, f.hash
	cfg.Audit = func(e identity.Event) {
		f.mu.Lock()
		f.events[e.Kind]++
		fn := f.onLogin
		if e.Kind != identity.EventLogin {
			fn = nil
		} else {
			f.onLogin = nil
		}
		f.mu.Unlock()
		if fn != nil {
			fn()
		}
	}
	id, err := identity.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.Store = New(id, cfg.Audit)
	for name, role := range map[string]identity.Role{"admin": identity.Administrator, "op": identity.Operator} {
		if _, err := id.Create(identity.NewAccount{Name: name, Password: pwOp, Role: role}, identity.Actor{}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// basic is a request with Basic credentials from source.
func (f *basicFixture) basic(t *testing.T, name, password, source string) error {
	t.Helper()
	acc, err := f.Login(basicContext(t.Context(), source), name, password)
	if err == nil && acc.UserName != name {
		t.Errorf("Login(%q) = %+v", name, acc)
	}
	return err
}

func basicContext(ctx context.Context, source string) context.Context {
	return auth.WithSource(context.WithValue(ctx, basicKey{}, true), source)
}

// remember logs op in, so that its password is remembered.
func (f *basicFixture) remember(t *testing.T) {
	t.Helper()
	if err := f.basic(t, "op", pwOp, "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	if n := f.checksOf(func() { _ = f.basic(t, "op", pwOp, "192.0.2.1") }); n != 0 {
		t.Fatalf("the second request made %d checks", n)
	}
}

func (f *basicFixture) checksOf(fn func()) int32 {
	n := f.hash.checks.Load()
	fn()
	return f.hash.checks.Load() - n
}

// change updates op from the console.
func (f *basicFixture) change(t *testing.T, e identity.Edit) {
	t.Helper()
	if _, _, err := f.id.Update("op", e, identity.Actor{}); err != nil {
		t.Fatal(err)
	}
}

func (f *basicFixture) lockout(t *testing.T) {
	t.Helper()
	if err := f.id.UpdatePolicy(func(p *identity.Policy) {
		p.LockoutThreshold, p.LockoutDuration, p.LockoutCounterResetAfter = 2, 10*time.Second, 10*time.Second
	}, identity.Actor{}); err != nil {
		t.Fatal(err)
	}
}

func (f *basicFixture) fail(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		if err := f.basic(t, "op", pwOther, fmt.Sprintf("198.51.100.%d", i)); !errors.Is(err, auth.InvalidLogin()) {
			t.Fatalf("a wrong password: %v", err)
		}
	}
}

// TestBasicEnds has each thing that ends a remembered password, or does not.
func TestBasicEnds(t *testing.T) {
	for _, tt := range []struct {
		name   string
		do     func(t *testing.T, f *basicFixture)
		checks int32 // of the next request with the password
		ok     bool
	}{
		{"nothing", func(*testing.T, *basicFixture) {}, 0, true},
		{"just before the lifetime", func(*testing.T, *basicFixture) { time.Sleep(BasicLifetime - 1) }, 0, true},
		{"the lifetime", func(*testing.T, *basicFixture) { time.Sleep(BasicLifetime) }, 1, true},
		{"the lifetime, in use", func(t *testing.T, f *basicFixture) {
			for range 6 {
				time.Sleep(BasicLifetime / 6)
				if n := f.checksOf(func() { _ = f.basic(t, "op", pwOp, "") }); n != 0 {
					return
				}
			}
			t.Error("use kept the password")
		}, 0, true},
		{"password", func(t *testing.T, f *basicFixture) { f.change(t, identity.Edit{Password: new(pwOther)}) }, 1, false},
		{"password set to the same", func(t *testing.T, f *basicFixture) { f.change(t, identity.Edit{Password: new(pwOp)}) }, 1, true},
		{"role", func(t *testing.T, f *basicFixture) { f.change(t, identity.Edit{Role: new(identity.ReadOnly)}) }, 1, true},
		{"disabled", func(t *testing.T, f *basicFixture) { f.change(t, identity.Edit{Enabled: new(false)}) }, 1, false},
		{"must change", func(t *testing.T, f *basicFixture) { f.change(t, identity.Edit{MustChange: new(true)}) }, 1, true},
		{"deleted", func(t *testing.T, f *basicFixture) {
			if err := f.id.Delete("op", identity.Actor{}); err != nil {
				t.Fatal(err)
			}
		}, 1, false},
		{"locked", func(t *testing.T, f *basicFixture) { f.lockout(t); f.fail(t, 2) }, 0, false},
		{"locked and over", func(t *testing.T, f *basicFixture) {
			f.lockout(t)
			f.fail(t, 2)
			time.Sleep(11 * time.Second)
		}, 1, true},
		{"locked and unlocked", func(t *testing.T, f *basicFixture) {
			f.lockout(t)
			f.fail(t, 2)
			if err := f.id.Unlock("op", identity.Actor{}); err != nil {
				t.Fatal(err)
			}
		}, 1, true},
		{"change of another account", func(t *testing.T, f *basicFixture) {
			if _, _, err := f.id.Update("admin", identity.Edit{Password: new(pwOther)}, identity.Actor{}); err != nil {
				t.Fatal(err)
			}
		}, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newBasic(t)
				f.remember(t)
				tt.do(t, f)
				var err error
				if n := f.checksOf(func() { err = f.basic(t, "op", pwOp, "192.0.2.1") }); n != tt.checks || (err == nil) != tt.ok {
					t.Errorf("%d checks, %v, want %d checks, ok %t", n, err, tt.checks, tt.ok)
				}
			})
		})
	}
}

// TestBasicMustChange: such an account is checked every time.
func TestBasicMustChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newBasic(t)
		f.change(t, identity.Edit{MustChange: new(true)})
		for range 2 {
			if n := f.checksOf(func() { _ = f.basic(t, "op", pwOp, "") }); n != 1 {
				t.Errorf("%d checks, want 1", n)
			}
		}
	})
}

// TestBasicChangedDuringCheck changes the account while a password is being
// checked: the result must not be used afterwards.
func TestBasicChangedDuringCheck(t *testing.T) {
	for _, tt := range []struct {
		name string
		edit identity.Edit
	}{
		{"password", identity.Edit{Password: new(pwOther)}},
		{"disabled", identity.Edit{Enabled: new(false)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newBasic(t)
				var wg sync.WaitGroup
				for range 2 { // one checks, one joins
					wg.Go(func() {
						if err := f.basic(t, "op", pwOp, "192.0.2.1"); err == nil {
							t.Error("logged in with a login from before the change")
						}
					})
				}
				time.Sleep(checkTime / 2)
				f.change(t, tt.edit)
				wg.Wait()
				if err := f.basic(t, "op", pwOp, "192.0.2.1"); err == nil {
					t.Error("logged in after the change")
				}
			})
		})
	}
	// The change may also come between the end of the check and its use.
	t.Run("result of an earlier state", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newBasic(t)
			f.remember(t)
			e := f.verified.entries["op"]
			f.change(t, identity.Edit{Password: new(pwOther)})
			f.verified.put(e)
			if err := f.basic(t, "op", pwOp, "192.0.2.1"); err == nil {
				t.Error("logged in with the old password")
			}
			c := &check{done: make(chan struct{}), ok: true, entry: e}
			close(c.done)
			if _, err := f.verified.join(t.Context(), c, "op", pwOp, "192.0.2.1"); err == nil {
				t.Error("logged in with the check of another request from before the change")
			}
		})
	})
}

// TestBasicLockedRightAfterTheCheck locks the account before the result of
// the check is kept, which must count as a lockout after it.
func TestBasicLockedRightAfterTheCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newBasic(t)
		f.lockout(t)
		f.onLogin = func() {
			f.fail(t, 2)
			time.Sleep(time.Second)
		}
		if err := f.basic(t, "op", pwOp, "192.0.2.1"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(11 * time.Second) // the lockout is over
		if n := f.checksOf(func() { _ = f.basic(t, "op", pwOp, "192.0.2.1") }); n != 1 {
			t.Errorf("%d checks after a lockout, want 1", n)
		}
	})
}

// TestBasicKeepsNoCredentials: the name of a request is a part of the string
// that has the password too, so that keeping it would keep both.
func TestBasicKeepsNoCredentials(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newBasic(t)
		credentials := strings.Clone("op:" + pwOp)
		if err := f.basic(t, credentials[:2], credentials[3:], ""); err != nil {
			t.Fatal(err)
		}
		for name := range f.verified.entries {
			if unsafe.StringData(name) == unsafe.StringData(credentials) {
				t.Error("the entry holds on to the credentials of the request")
			}
		}
	})
}

// TestBasicThrottled: a right password must not be found, or told apart, by
// one who may not try, and a hit must not give others more tries.
func TestBasicThrottled(t *testing.T) {
	t.Run("address", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newBasic(t)
			f.remember(t)
			const attacker = "203.0.113.9"
			for i := range 8 {
				_ = f.basic(t, fmt.Sprintf("name%d", i), pwOther, attacker)
			}
			for _, pw := range []string{pwOther, pwOp} {
				if _, ok := errors.AsType[*auth.ThrottledError](f.basic(t, "op", pw, attacker)); !ok {
					t.Errorf("password %q was not refused", pw)
				}
			}
			if n := f.checksOf(func() { _ = f.basic(t, "op", pwOp, "192.0.2.1") }); n != 0 {
				t.Errorf("the client at its own address: %d checks", n)
			}
		})
	})
	t.Run("address while the password is being checked", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newBasic(t)
			const attacker = "203.0.113.9"
			for i := range 8 {
				_ = f.basic(t, fmt.Sprintf("name%d", i), pwOther, attacker)
			}
			go func() { _ = f.basic(t, "op", pwOp, "192.0.2.1") }()
			synctest.Wait()
			start := time.Now()
			if _, ok := errors.AsType[*auth.ThrottledError](f.basic(t, "op", pwOp, attacker)); !ok || time.Since(start) != 0 {
				t.Errorf("not refused at once, after %v", time.Since(start))
			}
			time.Sleep(checkTime)
		})
	})
	t.Run("address after it joined the check", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newBasic(t)
			f.remember(t)
			const attacker = "203.0.113.9"
			for i := range 8 {
				_ = f.basic(t, fmt.Sprintf("name%d", i), pwOther, attacker)
			}
			c := &check{done: make(chan struct{}), ok: true, entry: f.verified.entries["op"]}
			close(c.done)
			if _, err := f.verified.join(t.Context(), c, "op", pwOp, attacker); !errors.Is(err, identity.ErrThrottled) {
				t.Errorf("= %v, want ErrThrottled", err)
			}
		})
	})
	t.Run("name, by others", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newBasic(t)
			f.remember(t)
			f.fail(t, 6) // the delays of the fourth and fifth pass meanwhile
			if !f.id.Throttled("op", "192.0.2.77") {
				t.Fatal("the name is not delayed")
			}
			for _, checks := range []int32{0, 1} {
				var err error
				if n := f.checksOf(func() { err = f.basic(t, "op", pwOp, "192.0.2.1") }); n != checks || err != nil {
					t.Errorf("the client at its known address: %d checks, %v, want %d", n, err, checks)
				}
				time.Sleep(BasicLifetime)
			}
		})
	})
	t.Run("hits keep the count", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newBasic(t)
			f.remember(t)
			// The delays of the fourth and fifth pass during their checks.
			for i := range 6 {
				f.fail(t, 1)
				if i < 5 {
					if n := f.checksOf(func() { _ = f.basic(t, "op", pwOp, "192.0.2.1") }); n != 0 {
						t.Fatalf("after %d failures: %d checks", i+1, n)
					}
				}
			}
			if !f.id.Throttled("op", "192.0.2.77") {
				t.Error("the sixth failure does not slow down the name: a hit cleared the others")
			}
		})
	})
}

// TestBasicWrongPassword: it costs the same with and without a remembered
// one, and is never remembered.
func TestBasicWrongPassword(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newBasic(t)
		f.remember(t)
		for range 2 {
			start := time.Now()
			if n := f.checksOf(func() { f.fail(t, 1) }); n != 1 || time.Since(start) != checkTime {
				t.Errorf("%d checks in %v, want 1 in %v", n, time.Since(start), checkTime)
			}
		}
		if e := f.verified.entries; len(e) != 1 {
			t.Errorf("%d entries", len(e))
		}
	})
}

func TestBasicParallel(t *testing.T) {
	for _, tt := range []struct {
		name, password string
		checks         int32
		ok             bool
	}{
		{"right", pwOp, 1, true},
		{"wrong", pwOther, 4, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newBasic(t)
				n := f.checksOf(func() {
					var wg sync.WaitGroup
					for i := range 4 {
						wg.Go(func() {
							if err := f.basic(t, "op", tt.password, fmt.Sprintf("192.0.2.%d", i)); (err == nil) != tt.ok {
								t.Errorf("request %d: %v", i, err)
							}
						})
					}
					wg.Wait()
				})
				if n != tt.checks {
					t.Errorf("%d checks, want %d", n, tt.checks)
				}
				if got := f.events[identity.EventLogin]; tt.ok && got != 4 {
					t.Errorf("%d login events for logins from 4 addresses", got)
				}
				if len(f.verified.checks) != 0 {
					t.Error("a finished check is still there")
				}
			})
		})
	}
}

// TestBasicCancelled cancels one request of several with the same password.
func TestBasicCancelled(t *testing.T) {
	for _, first := range []bool{true, false} {
		t.Run(fmt.Sprintf("first=%t", first), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newBasic(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var wg sync.WaitGroup
				start := func(ctx context.Context, check func(error)) {
					wg.Go(func() {
						_, err := f.Login(basicContext(ctx, "192.0.2.1"), "op", pwOp)
						check(err)
					})
					synctest.Wait()
				}
				stays := func(err error) {
					if err != nil {
						t.Errorf("a request that was not cancelled: %v", err)
					}
				}
				began := time.Now()
				if first {
					start(ctx, func(error) {})
				}
				start(t.Context(), stays)
				if !first {
					start(ctx, func(err error) {
						if !errors.Is(err, auth.ErrBusy) || time.Since(began) != 0 {
							t.Errorf("the cancelled one: %v after %v", err, time.Since(began))
						}
					})
				}
				start(t.Context(), stays)
				cancel()
				wg.Wait()
				if n := f.hash.checks.Load(); n != 1 {
					t.Errorf("%d checks", n)
				}
			})
		})
	}
}

func TestBasicBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newBasic(t)
		for i := range maxVerified + 2 {
			name := fmt.Sprintf("user%d", i)
			if _, err := f.id.Create(identity.NewAccount{Name: name, Password: pwOp, Role: identity.ReadOnly}, identity.Actor{}); err != nil {
				t.Fatal(err)
			}
			if err := f.basic(t, name, pwOp, ""); err != nil {
				t.Fatal(err)
			}
		}
		if n := len(f.verified.entries); n != maxVerified {
			t.Errorf("%d entries, want %d", n, maxVerified)
		}
		for _, tt := range []struct {
			user   int
			checks int32
		}{{maxVerified + 1, 0}, {2, 0}, {1, 1}} {
			if n := f.checksOf(func() { _ = f.basic(t, fmt.Sprintf("user%d", tt.user), pwOp, "") }); n != tt.checks {
				t.Errorf("user%d: %d checks, want %d", tt.user, n, tt.checks)
			}
		}
	})
}

// TestBasicFromAnotherAddressIsReported uses a remembered password from
// several addresses: each leaves one event, although nothing is checked.
func TestBasicFromAnotherAddressIsReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newBasic(t)
		f.remember(t)
		login := func(source string, events int) {
			t.Helper()
			before := f.events[identity.EventLogin]
			if n := f.checksOf(func() {
				if err := f.basic(t, "op", pwOp, source); err != nil {
					t.Error(err)
				}
			}); n != 0 {
				t.Errorf("%s: %d checks", source, n)
			}
			if got := f.events[identity.EventLogin] - before; got != events {
				t.Errorf("%s: %d events, want %d", source, got, events)
			}
		}
		login("192.0.2.1", 0)
		login("192.0.2.2", 1)
		login("192.0.2.2", 0)
		login("2001:db8::1", 1)
		login("2001:db8::2", 0)
		login("192.0.2.1", 0)
		for i := range 2 * maxSources {
			login(fmt.Sprintf("198.51.100.%d", i), 1)
		}
		if n := len(f.verified.entries["op"].sources); n != maxSources {
			t.Errorf("%d addresses are remembered", n)
		}
		time.Sleep(BasicLifetime)
		// Two at once share the check, but not the address.
		before := f.events[identity.EventLogin]
		var wg sync.WaitGroup
		for _, source := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.2"} {
			wg.Go(func() { _ = f.basic(t, "op", pwOp, source) })
		}
		wg.Wait()
		if got := f.events[identity.EventLogin] - before; got != 2 {
			t.Errorf("%d events for logins from 2 addresses at once", got)
		}
	})
}

func TestDigestIsUnambiguous(t *testing.T) {
	v := newVerified(nil, nil)
	if v.digest("ab", "c") == v.digest("a", "bc") {
		t.Error("two logins have the same digest")
	}
	if v.digest("ab", "c") == newVerified(nil, nil).digest("ab", "c") {
		t.Error("the key is the same after a restart")
	}
}

// TestBasicOnly checks which logins of a request may use a remembered
// password.
func TestBasicOnly(t *testing.T) {
	for _, tt := range []struct {
		name, method, path string
		basic, principal   bool
		want               bool
	}{
		{"Basic", http.MethodGet, "/redfish/v1/Systems", true, false, true},
		{"Basic, list of sessions", http.MethodGet, auth.SessionsURI, true, false, true},
		{"no credentials", http.MethodGet, "/redfish/v1/Systems", false, false, false},
		{"session login", http.MethodPost, auth.SessionsURI, false, false, false},
		{"session login with Basic too", http.MethodPost, auth.SessionsURI + "/", true, false, false},
		{"ChangePassword", http.MethodPost, auth.AccountsURI + "/op/Actions/ManagerAccount.ChangePassword", true, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, nil)
			if tt.basic {
				r.SetBasicAuth("op", pwOp)
			}
			Basic(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				ctx := r.Context()
				if tt.principal {
					ctx = auth.WithPrincipal(ctx, auth.Principal{Account: auth.Account{UserName: "op"}})
				}
				if got := isBasic(ctx); got != tt.want {
					t.Errorf("isBasic = %t, want %t", got, tt.want)
				}
			})).ServeHTTP(httptest.NewRecorder(), r)
		})
	}
}
