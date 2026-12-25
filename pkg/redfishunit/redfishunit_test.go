// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishunit_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/blobkv"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
	"src.kyanite.computer/cairn/pkg/redfishunit"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/redfish/auth"
)

const testPassword = "correct horse battery"

func newConfig(t *testing.T) redfishunit.Config {
	t.Helper()
	store, err := cfgstore.OpenRAMPage(2<<20, cfgstore.MaxRAMPageSize)
	if err != nil {
		t.Fatal(err)
	}
	c := redfishunit.DefaultConfig()
	c.Cfg = config.New(store, config.Defaults{})
	c.Store = store
	c.Prompt = func(string) (string, error) { return "", errors.New("no terminal") }
	return c
}

func createAdmin(t *testing.T, u *redfishunit.Unit) {
	t.Helper()
	req := auth.NewAccount{UserName: "admin", Password: testPassword, RoleID: auth.Administrator}
	if err := u.Accounts.CreateAccount(context.Background(), req); err != nil {
		t.Fatal(err)
	}
}

func platform() *redfishbmc.Config {
	p := redfishtest.New().Config()
	return &p
}

func run(t *testing.T, cmd func([]string) (string, error), args ...string) string {
	t.Helper()
	out, err := cmd(args)
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return out
}

func TestNormalize(t *testing.T) {
	full := newConfig(t)
	for _, tc := range []struct {
		name string
		edit func(*redfishunit.Config)
		want error
	}{
		{"complete", func(*redfishunit.Config) {}, nil},
		{"no configuration", func(c *redfishunit.Config) { c.Cfg = nil }, redfishunit.ErrNoConfig},
		{"no prompt", func(c *redfishunit.Config) { c.Prompt = nil }, redfishunit.ErrNoPrompt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := full
			tc.edit(&c)
			if err := c.Normalize(); !errors.Is(err, tc.want) {
				t.Fatalf("Normalize = %v, want %v", err, tc.want)
			}
			if _, err := redfishunit.New(c); !errors.Is(err, tc.want) {
				t.Fatalf("New = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestRedfishCommand(t *testing.T) {
	const back = "on again after a restart"
	for _, tc := range []struct {
		name string
		kept bool
		args []string
		want []string
		not  []string
	}{
		{"show", false, nil, []string{"Redfish: on", "Network management: network not started"}, []string{"restart"}},
		{"off", true, []string{"off"}, []string{"Redfish: off"}, []string{"Network management", "restart"}},
		{"off, store in RAM", false, []string{"off"}, []string{"Redfish: off", back}, nil},
		{"on", false, []string{"on"}, []string{"Redfish: on"}, []string{"restart"}},
		{"unknown", false, []string{"maybe"}, []string{"usage: redfish [on|off]"}, []string{"Redfish:"}},
		{"too many", false, []string{"on", "off"}, []string{"usage: redfish [on|off]"}, []string{"Redfish:"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newConfig(t)
			c.Kept = tc.kept
			u, err := redfishunit.New(c)
			if err != nil {
				t.Fatal(err)
			}
			out := run(t, u.Toggle.Run, tc.args...)
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("output %q lacks %q", out, w)
				}
			}
			for _, w := range tc.not {
				if strings.Contains(out, w) {
					t.Errorf("output %q has %q", out, w)
				}
			}
		})
	}
}

// TestOffWithoutStore turns a service that listens off while the store takes no
// writes: the listener is closed all the same, and the command says what a
// restart brings.
func TestOffWithoutStore(t *testing.T) {
	c := newConfig(t)
	c.Platform, c.Kept = platform(), true
	ln, addr := listener(t, &c)
	c.Certs = &memCerts{}
	u, stop := start(t, c)
	defer stop()
	<-ln
	fill(t, &c)
	out := run(t, u.Toggle.Run, "off")
	for _, w := range []string{"Redfish: off", "could not be stored", "on again after a restart"} {
		if !strings.Contains(out, w) {
			t.Errorf("output %q lacks %q", out, w)
		}
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		st, err := u.Service.Status()
		if st == redfishbmc.StateDisabled && err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Status = %q, %v", st, err)
		}
	}
	if conn, err := net.Dial("tcp", addr); err == nil {
		conn.Close()
		t.Error("the port is still open")
	}
}

// listener makes c listen on a port of the host. The channel is closed when the
// service opens it.
func listener(t *testing.T, c *redfishunit.Config) (<-chan struct{}, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	opened := make(chan struct{})
	c.Listen = func(int) (net.Listener, error) {
		close(opened)
		return ln, nil
	}
	return opened, ln.Addr().String()
}

// start makes a unit with an administrator, unless it has one, and runs its
// service until stop.
func start(t *testing.T, c redfishunit.Config) (u *redfishunit.Unit, stop func()) {
	t.Helper()
	u, err := redfishunit.New(c)
	if err != nil {
		t.Fatal(err)
	}
	if !u.Identity.HasEnabledAdmin() {
		createAdmin(t, u)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- u.Service.Run(ctx) }()
	return u, func() {
		cancel()
		<-done
	}
}

// TestRestartKeeps makes two units on one store, as two boots of a BMC do: the
// second has the account and the certificates of the first, which clients may
// have pinned.
func TestRestartKeeps(t *testing.T) {
	c := newConfig(t)
	c.Platform, c.Kept = platform(), true
	boot := func() (*redfishunit.Unit, []byte) {
		opened, addr := listener(t, &c)
		u, stop := start(t, c)
		defer stop()
		<-opened
		conn, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		return u, conn.ConnectionState().PeerCertificates[0].Raw
	}
	_, first := boot()
	u, second := boot()
	if !bytes.Equal(first, second) {
		t.Error("the certificate changed with the restart")
	}
	if _, err := u.Accounts.Login(context.Background(), "admin", testPassword); err != nil {
		t.Errorf("the account is gone after the restart: %v", err)
	}
	for _, name := range []string{"dev.tls.mldsa65", "dev.tls.p384"} {
		if _, err := c.Store.Get(name); err != nil {
			t.Errorf("%s in the store: %v", name, err)
		}
	}
}

// TestEntropy: without a healthy random number generator no key is made, the
// status says why, and the service stays up.
func TestEntropy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newConfig(t)
		c.Platform = platform()
		c.Entropy = func() error { return errors.New("rng is stuck") }
		c.Listen = func(int) (net.Listener, error) {
			t.Error("listened")
			return nil, errors.New("listened")
		}
		u, stop := start(t, c)
		defer stop()
		time.Sleep(time.Minute)
		if st, err := u.Service.Status(); st != redfishbmc.StateFailed || err == nil || !strings.Contains(err.Error(), "rng is stuck") {
			t.Errorf("Status = %q, %v", st, err)
		}
		if out := run(t, u.Users.Run, "list"); !strings.Contains(out, "rng is stuck") {
			t.Errorf("user list = %q, want the reason", out)
		}
	})
}

func TestAccountsAreKept(t *testing.T) {
	c := newConfig(t)
	c.Kept = true
	u, err := redfishunit.New(c)
	if err != nil {
		t.Fatal(err)
	}
	createAdmin(t, u)
	if out := run(t, u.Users.Run, "list"); strings.Contains(out, "RAM only") {
		t.Errorf("accounts of a kept store are called RAM only:\n%s", out)
	}

	u2, err := redfishunit.New(c)
	if err != nil {
		t.Fatal(err)
	}
	if acc, ok := u2.Accounts.Get("admin"); !ok || acc.RoleID != auth.Administrator {
		t.Errorf("the account is not there after the unit was opened again: %+v, %t", acc, ok)
	}
	if _, err := u2.Accounts.Login(context.Background(), "admin", testPassword); err != nil {
		t.Errorf("login after reopening: %v", err)
	}
	if _, ok := u2.Identity.Get("admin"); !ok {
		t.Error("the identity store does not have the account")
	}
}

// fill writes records until the volume takes no more.
func fill(t *testing.T, c *redfishunit.Config) {
	t.Helper()
	for i, page := 0, make([]byte, 3000); len(page) > 0; i++ {
		if c.Store.Set(fmt.Sprintf("fill%d", i), page) != nil {
			page = page[:len(page)/2]
		}
	}
}

// TestAccountsNotKept: the store of the configuration is kept, but the one of
// the accounts does not open, so that they are in RAM. The user has to be told.
func TestAccountsNotKept(t *testing.T) {
	c := newConfig(t)
	c.Kept = true
	fill(t, &c)
	u, err := redfishunit.New(c)
	if err != nil {
		t.Fatal(err)
	}
	createAdmin(t, u)
	if out := run(t, u.Users.Run, "list"); !strings.Contains(out, "RAM only") {
		t.Errorf("user list does not say that a restart loses the accounts:\n%s", out)
	}
}

// TestEraser: a password changed on a store that is kept makes an erase due,
// which a later start still knows of, and one in RAM has no eraser.
func TestEraser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newConfig(t)
		u, err := redfishunit.New(c)
		if err != nil {
			t.Fatal(err)
		}
		if u.Eraser != nil {
			t.Error("an eraser for a store that is not kept")
		}

		c.Kept = true
		if u, err = redfishunit.New(c); err != nil {
			t.Fatal(err)
		}
		createAdmin(t, u)
		due := func() bool {
			t.Helper()
			ns, err := c.Store.Namespace("eraser")
			if err != nil {
				t.Fatal(err)
			}
			keys, err := ns.Keys()
			if err != nil {
				t.Fatal(err)
			}
			return len(keys) > 0
		}
		if due() {
			t.Error("a new account makes an erase due")
		}
		if _, _, err := u.Identity.Update("admin", identity.Edit{Password: new("another long pass phrase")}, identity.Actor{}); err != nil {
			t.Fatal(err)
		}
		if !due() {
			t.Error("a changed password makes no erase due")
		}

		if u, err = redfishunit.New(c); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- u.Eraser.Run(ctx) }()
		time.Sleep(time.Minute)
		if due() {
			t.Error("not erased after the restart")
		}
		cancel()
		<-done

		saveBlob(t, c, "redfish.accounts")
		if _, err := redfishunit.New(c); err != nil {
			t.Fatal(err)
		}
		if !due() {
			t.Error("the deleted accounts of an earlier version make no erase due")
		}
	})
}

// TestEraserLeftovers: what a failed delete left of the accounts of an earlier
// version is deleted at the next start, which makes an erase due.
func TestEraserLeftovers(t *testing.T) {
	c := newConfig(t)
	c.Kept = true
	saveBlob(t, c, "redfish.accounts")
	if err := c.Store.Delete("redfish.accounts"); err != nil {
		t.Fatal(err)
	}
	if _, err := redfishunit.New(c); err != nil {
		t.Fatal(err)
	}
	keys, err := c.Store.Keys()
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(keys, func(k string) bool { return strings.HasPrefix(k, "redfish.accounts") }); i >= 0 {
		t.Errorf("%s is still in the store", keys[i])
	}
	ns, err := c.Store.Namespace("eraser")
	if err != nil {
		t.Fatal(err)
	}
	if keys, err := ns.Keys(); err != nil || len(keys) == 0 {
		t.Errorf("no erase is due: %v, %v", keys, err)
	}
}

func saveBlob(t *testing.T, c redfishunit.Config, key string) {
	t.Helper()
	blobs, err := blobkv.New(blobkv.Config{
		KV:         c.Store,
		IsNotFound: func(err error) bool { return errors.Is(err, cfgstore.ErrNotFound) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := blobs.Save(key, []byte("# accounts of the first releases\n")); err != nil {
		t.Fatal(err)
	}
}

// TestLegacyAccounts checks when the accounts of the first releases are
// deleted: only once a store that is kept has an administrator.
func TestLegacyAccounts(t *testing.T) {
	const key, notUsed, deleted, unreadable = "redfish.accounts", "are not used", "were deleted", "cannot read"
	admin := func(t *testing.T, c *redfishunit.Config) {
		t.Helper()
		u, err := redfishunit.New(*c)
		if err != nil {
			t.Fatal(err)
		}
		createAdmin(t, u)
	}
	for _, tt := range []struct {
		name  string
		kept  bool
		setup func(*testing.T, *redfishunit.Config)
		gone  bool
		log   string
	}{
		{"no administrator yet", true, nil, false, notUsed},
		{"an administrator", true, admin, true, deleted},
		{"an administrator in RAM", false, admin, false, notUsed},
		{"the new store does not open", true, fill, false, notUsed},
		{"only a disabled administrator", true, func(t *testing.T, c *redfishunit.Config) {
			u, err := redfishunit.New(*c)
			if err != nil {
				t.Fatal(err)
			}
			req := auth.NewAccount{UserName: "off", Password: testPassword, RoleID: auth.Administrator, Disabled: true}
			if err := u.Accounts.CreateAccount(context.Background(), req); err != nil {
				t.Fatal(err)
			}
		}, false, notUsed},
		{"unreadable", true, func(t *testing.T, c *redfishunit.Config) {
			admin(t, c)
			saveBlob(t, *c, key)
			if err := c.Store.Set(key, []byte("not a head")); err != nil {
				t.Fatal(err)
			}
		}, false, unreadable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := newConfig(t)
			c.Kept = tt.kept
			saveBlob(t, c, key)
			if tt.setup != nil {
				tt.setup(t, &c)
			}
			before, err := c.Store.Keys()
			if err != nil {
				t.Fatal(err)
			}
			var log strings.Builder
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			t.Cleanup(func() { slog.SetDefault(old) })
			if _, err := redfishunit.New(c); err != nil {
				t.Fatal(err)
			}
			after, err := c.Store.Keys()
			if err != nil {
				t.Fatal(err)
			}
			has := func(keys []string) bool {
				return slices.ContainsFunc(keys, func(k string) bool { return strings.HasPrefix(k, key) })
			}
			if !has(before) || has(after) == tt.gone {
				t.Errorf("old accounts before %t, after %t, want them gone: %t", has(before), has(after), tt.gone)
			}
			for _, line := range []string{notUsed, deleted, unreadable} {
				if n := strings.Count(log.String(), line); (n == 1) != (line == tt.log) {
					t.Errorf("%d lines with %q:\n%s", n, line, &log)
				}
			}
		})
	}
	t.Run("none", func(t *testing.T) {
		c := newConfig(t)
		var log strings.Builder
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
		t.Cleanup(func() { slog.SetDefault(old) })
		if _, err := redfishunit.New(c); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(log.String(), "earlier version") {
			t.Errorf("a new device logs about old accounts:\n%s", &log)
		}
	})
}

func TestNoNetwork(t *testing.T) {
	u, err := redfishunit.New(newConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	if u.Service != nil {
		t.Fatal("a unit without a platform has a service")
	}
	if got := len(u.Commands()); got != 2 {
		t.Fatalf("%d commands, want 2", got)
	}
	if out := run(t, u.Users.Run, "list"); !strings.Contains(out, "network not started") {
		t.Fatalf("user list = %q", out)
	}
}

// TestWaiting checks what the service waits for before it opens a socket.
func TestWaiting(t *testing.T) {
	for _, tc := range []struct {
		name  string
		admin bool
		off   bool
		want  redfishbmc.State
	}{
		{"no administrator", false, false, redfishbmc.StateNoAdmin},
		{"opted out", true, true, redfishbmc.StateDisabled},
		{"opted out without administrator", false, true, redfishbmc.StateDisabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newConfig(t)
				c.Platform = platform()
				c.Listen = func(int) (net.Listener, error) {
					t.Error("listened")
					return nil, errors.New("listened")
				}
				u, err := redfishunit.New(c)
				if err != nil {
					t.Fatal(err)
				}
				if tc.admin {
					createAdmin(t, u)
				}
				if tc.off {
					if err := c.Cfg.SetRedfishEnabled(false); err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { done <- u.Service.Run(ctx) }()
				synctest.Wait()
				if st, err := u.Service.Status(); st != tc.want || err != nil {
					t.Errorf("Status = %q, %v, want %q", st, err, tc.want)
				}
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Errorf("Run = %v", err)
				}
			})
		})
	}
}

// memCerts is a pqtls.Store in RAM.
type memCerts struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (s *memCerts) Get(key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[key], nil
}

func (s *memCerts) Set(key string, val []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string][]byte{}
	}
	s.m[key] = val
	return nil
}

// syncBuffer is a log that is read while it is written.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestServe(t *testing.T) {
	var buf syncBuffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)
	c := newConfig(t)
	c.Platform = platform()
	c.Hosts = func() []string { return []string{"unit.test"} }
	certs := &memCerts{}
	c.Certs = certs
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c.Port = 8443
	opened := make(chan struct{})
	var port int
	c.Listen = func(p int) (net.Listener, error) {
		port = p
		close(opened)
		return ln, nil
	}
	u, err := redfishunit.New(c)
	if err != nil {
		t.Fatal(err)
	}
	createAdmin(t, u)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- u.Service.Run(ctx) }()
	<-opened
	if port != 8443 {
		t.Errorf("listened on port %d, want 8443", port)
	}

	conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := conn.ConnectionState().PeerCertificates[0].DNSNames; len(got) != 1 || got[0] != "unit.test" {
		t.Errorf("certificate names = %v, want [unit.test]", got)
	}
	conn.Close()
	for _, key := range []string{"dev.tls.mldsa65", "dev.tls.p384"} {
		if len(certs.m[key]) == 0 {
			t.Errorf("certificate %q is not in the store", key)
		}
	}

	// A login of Redfish is in the table of the unit, and its end in the log.
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	defer client.CloseIdleConnections()
	resp, err := client.Post("https://"+ln.Addr().String()+auth.SessionsURI, "application/json",
		strings.NewReader(`{"UserName":"admin","Password":"`+testPassword+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	list := u.Sessions.List()
	if resp.StatusCode != http.StatusCreated || len(list) != 1 || list[0].Account != "admin" || list[0].Source != "127.0.0.1" {
		t.Fatalf("login: status %d, sessions %+v", resp.StatusCode, list)
	}
	u.Sessions.End(list[0].ID, identity.Actor{})
	if !strings.Contains(buf.String(), "event=session-ended subject=admin") {
		t.Errorf("the end of the session is not in the log:\n%s", buf.String())
	}
	if st, _ := u.Service.Status(); st != redfishbmc.StateListening {
		t.Errorf("Status = %q", st)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}
