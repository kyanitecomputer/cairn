// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/passhash"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
	"src.kyanite.computer/core/cryptopolicy"
	"src.kyanite.computer/core/pqtls"
	"src.kyanite.computer/redfish/auth"
)

// certsFrom is when the certificates of the tests start to be valid.
var certsFrom = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

// pipeListener is a net.Listener whose connections the test makes.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{} }

// dial returns the client end of a new connection.
func (l *pipeListener) dial() net.Conn {
	c, s := net.Pipe()
	l.conns <- s
	return c
}

type svcRig struct {
	accounts *auth.Accounts
	svc      *redfishbmc.Service
	ln       *pipeListener
	listens  []int
	certsErr error
	certs    []tls.Certificate
	roots    *x509.CertPool
}

func newSvcRig(t *testing.T, edit func(*redfishbmc.ServiceConfig, *svcRig)) *svcRig {
	t.Helper()
	hasher, err := passhash.New(fast)
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := auth.NewAccountsWith(&auth.Memory{}, hasher)
	if err != nil {
		t.Fatal(err)
	}
	h, err := redfishbmc.New(redfishtest.New().Config(), accounts)
	if err != nil {
		t.Fatal(err)
	}
	certCfg := pqtls.DefaultDeviceConfig("bmc")
	certCfg.NotBefore = certsFrom
	certs, _, err := pqtls.Provision(certCfg)
	if err != nil {
		t.Fatal(err)
	}
	r := &svcRig{accounts: accounts, ln: newPipeListener(), certs: certs, roots: x509.NewCertPool()}
	for _, c := range certs {
		x, _ := x509.ParseCertificate(c.Certificate[0])
		r.roots.AddCert(x)
	}
	cfg := redfishbmc.DefaultServiceConfig()
	cfg.Handler, cfg.Accounts = h, accounts
	cfg.Certificates = func() ([]tls.Certificate, error) { return r.certs, r.certsErr }
	cfg.Listen = func(port int) (net.Listener, error) { r.listens = append(r.listens, port); return r.ln, nil }
	if edit != nil {
		edit(&cfg, r)
	}
	if r.svc, err = redfishbmc.NewService(cfg); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *svcRig) addAdmin(t *testing.T) {
	t.Helper()
	if err := r.accounts.Create("admin", password, auth.Administrator); err != nil {
		t.Fatal(err)
	}
}

func (r *svcRig) state() redfishbmc.State {
	st, _ := r.svc.Status()
	return st
}

// run starts the service and returns what Run returns, once it does.
func (r *svcRig) run(ctx context.Context) <-chan error {
	done := make(chan error, 1)
	go func() { done <- r.svc.Run(ctx) }()
	return done
}

// TestNoListenerWithoutAdmin is the rule that a BMC nobody set up opens no
// socket, and no keys are made for it either.
func TestNoListenerWithoutAdmin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		certsAsked := false
		r := newSvcRig(t, func(c *redfishbmc.ServiceConfig, r *svcRig) {
			c.Certificates = func() ([]tls.Certificate, error) { certsAsked = true; return r.certs, nil }
		})
		ctx, cancel := context.WithCancel(t.Context())
		done := r.run(ctx)

		// Neither a wait nor accounts that are not administrators open it.
		time.Sleep(time.Hour)
		for name, role := range map[string]string{"oper": auth.Operator, "reader": auth.ReadOnly} {
			if err := r.accounts.Create(name, password, role); err != nil {
				t.Fatal(err)
			}
			r.svc.Notify()
		}
		time.Sleep(time.Hour)
		if len(r.listens) != 0 || certsAsked || r.state() != redfishbmc.StateNoAdmin {
			t.Fatalf("listens %v, certificates asked %v, state %q", r.listens, certsAsked, r.state())
		}

		r.addAdmin(t)
		r.svc.Notify()
		synctest.Wait()
		if len(r.listens) != 1 || r.listens[0] != 443 || r.state() != redfishbmc.StateListening {
			t.Fatalf("listens %v, state %q", r.listens, r.state())
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v, want context.Canceled", err)
		}
	})
}

// TestOptOut: an administrator and an address do not open a socket while the
// configuration opts out, and turning Redfish on opens it without a restart.
func TestOptOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var on atomic.Bool
		certsAsked := false
		r := newSvcRig(t, func(c *redfishbmc.ServiceConfig, r *svcRig) {
			c.Enabled = on.Load
			c.Certificates = func() ([]tls.Certificate, error) { certsAsked = true; return r.certs, nil }
		})
		r.addAdmin(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := r.run(ctx)
		for range 2 {
			time.Sleep(time.Hour)
			r.svc.Notify()
		}
		synctest.Wait()
		if len(r.listens) != 0 || certsAsked || r.state() != redfishbmc.StateDisabled {
			t.Fatalf("listens %v, certificates asked %v, state %q", r.listens, certsAsked, r.state())
		}

		on.Store(true)
		r.svc.Notify()
		synctest.Wait()
		if len(r.listens) != 1 || r.state() != redfishbmc.StateListening {
			t.Fatalf("listens %v, state %q after opting in", r.listens, r.state())
		}
		cancel()
		<-done
	})
}

// TestFindsAdminWithoutNotice: a service that was not told looks again.
func TestFindsAdminWithoutNotice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newSvcRig(t, nil)
		ctx, cancel := context.WithCancel(t.Context())
		done := r.run(ctx)
		synctest.Wait()
		r.addAdmin(t)
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if r.state() != redfishbmc.StateListening {
			t.Errorf("state %q, want it to have found the administrator", r.state())
		}
		cancel()
		<-done
	})
}

func TestDisabledAdminDoesNotCount(t *testing.T) {
	r := newSvcRig(t, nil)
	r.addAdmin(t)
	if !redfishbmc.HasAdministrator(r.accounts) {
		t.Fatal("an enabled administrator was not found")
	}
	if err := r.accounts.Create("admin2", password, auth.Administrator); err != nil {
		t.Fatal(err)
	}
	off := false
	if err := r.accounts.Update("admin", nil, &off); err != nil {
		t.Fatal(err)
	}
	if !redfishbmc.HasAdministrator(r.accounts) {
		t.Fatal("the second administrator was not found")
	}
	if err := r.accounts.Update("admin2", nil, &off); err == nil {
		t.Fatal("the last enabled administrator was disabled")
	}
}

func TestWaitsForAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		have := make(chan struct{})
		r := newSvcRig(t, func(c *redfishbmc.ServiceConfig, _ *svcRig) {
			c.WaitAddress = func(ctx context.Context) bool {
				select {
				case <-have:
					return true
				case <-ctx.Done():
					return false
				}
			}
		})
		r.addAdmin(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := r.run(ctx)
		synctest.Wait()
		if r.state() != redfishbmc.StateNoAddress || len(r.listens) != 0 {
			t.Fatalf("state %q, listens %v", r.state(), r.listens)
		}
		close(have)
		synctest.Wait()
		if r.state() != redfishbmc.StateListening {
			t.Fatalf("state %q", r.state())
		}
		cancel()
		<-done

		// An address that never comes does not outlive the context.
		r2 := newSvcRig(t, func(c *redfishbmc.ServiceConfig, _ *svcRig) {
			c.WaitAddress = func(ctx context.Context) bool { <-ctx.Done(); return false }
		})
		r2.addAdmin(t)
		ctx2, cancel2 := context.WithCancel(t.Context())
		done2 := r2.run(ctx2)
		synctest.Wait()
		cancel2()
		if err := <-done2; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
	})
}

func TestFailures(t *testing.T) {
	bad := errors.New("no entropy")
	tests := []struct {
		name string
		edit func(*redfishbmc.ServiceConfig, *svcRig)
	}{
		{"certificates", func(_ *redfishbmc.ServiceConfig, r *svcRig) { r.certsErr = bad }},
		{"listen", func(c *redfishbmc.ServiceConfig, _ *svcRig) {
			c.Listen = func(int) (net.Listener, error) { return nil, bad }
		}},
		{"no certificate for the tls config", func(_ *redfishbmc.ServiceConfig, r *svcRig) { r.certs = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newSvcRig(t, tt.edit)
				r.addAdmin(t)
				err := r.svc.Run(t.Context())
				if err == nil {
					t.Fatal("Run succeeded")
				}
				if st, serr := r.svc.Status(); st != redfishbmc.StateFailed || serr == nil {
					t.Errorf("status %q, %v", st, serr)
				}
			})
		})
	}
}

// TestHandshake serves a request over a real TLS handshake: the strict
// configuration refuses a client without a hybrid group, accepts one with it,
// and policy level 1 accepts the first too.
func TestHandshake(t *testing.T) {
	tests := []struct {
		name   string
		level  cryptopolicy.Level
		curves []tls.CurveID
		ok     bool
	}{
		{"hybrid client", 0, []tls.CurveID{tls.X25519MLKEM768}, true},
		{"P-384 hybrid client", 0, []tls.CurveID{tls.SecP384r1MLKEM1024}, true},
		{"classical client, strict", 0, []tls.CurveID{tls.X25519}, false},
		{"classical client, allowed", 1, []tls.CurveID{tls.X25519}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newSvcRig(t, func(c *redfishbmc.ServiceConfig, _ *svcRig) { c.TLSLevel = tt.level })
				r.addAdmin(t)
				ctx, cancel := context.WithCancel(t.Context())
				done := r.run(ctx)
				synctest.Wait()

				client := &http.Client{Transport: &http.Transport{
					DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
						c := tls.Client(r.ln.dial(), &tls.Config{
							ServerName: "bmc", RootCAs: r.roots, MinVersion: tls.VersionTLS13, CurvePreferences: tt.curves,
							// synctest's clock starts in 2000, before the certificate.
							Time: func() time.Time { return certsFrom.Add(24 * time.Hour) },
						})
						return c, c.Handshake()
					},
				}}
				req, _ := http.NewRequest(http.MethodGet, "https://bmc/redfish/v1/Chassis/1", nil)
				req.SetBasicAuth("admin", password)
				resp, err := client.Do(req)
				if (err == nil) != tt.ok {
					t.Fatalf("request = %v, want ok %v", err, tt.ok)
				}
				if err == nil {
					body, _ := io.ReadAll(resp.Body)
					resp.Body.Close()
					if resp.StatusCode != http.StatusOK || resp.TLS.Version != tls.VersionTLS13 {
						t.Errorf("status %d, TLS %x: %s", resp.StatusCode, resp.TLS.Version, body)
					}
				}
				client.CloseIdleConnections()
				cancel()
				<-done
			})
		})
	}
}

func TestConnectionLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := newPipeListener()
		ln := redfishbmc.Limit(base, 1)
		accepted := make(chan net.Conn, 2)
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				accepted <- c
			}
		}()
		c1 := base.dial()
		first := <-accepted
		// The second connection is not taken until the first is closed.
		c2 := make(chan net.Conn, 1)
		go func() { c2 <- base.dial() }()
		synctest.Wait()
		if len(accepted) != 0 {
			t.Fatal("a connection beyond the limit was accepted")
		}
		first.Close()
		first.Close() // closing twice frees one slot only
		synctest.Wait()
		if len(accepted) != 1 {
			t.Fatal("the next connection was not accepted after one closed")
		}
		ln.Close()
		synctest.Wait()
		_ = c1
		<-c2
	})
}
