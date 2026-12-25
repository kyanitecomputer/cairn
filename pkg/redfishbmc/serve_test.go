// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
	"src.kyanite.computer/core/cryptopolicy"
	"src.kyanite.computer/core/operator"
	"src.kyanite.computer/core/passhash"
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

	// The database never disables the last one, but a stored one may say so.
	mem := &auth.Memory{}
	hasher, err := passhash.New(fast)
	if err != nil {
		t.Fatal(err)
	}
	open := func() *auth.Accounts {
		a, err := auth.NewAccountsWith(mem, hasher)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	if err := open().Create("admin", password, auth.Administrator); err != nil {
		t.Fatal(err)
	}
	data, _ := mem.Load()
	disabled := bytes.Replace(data, []byte(" enabled "), []byte(" disabled "), 1)
	if bytes.Equal(data, disabled) {
		t.Fatalf("no enabled account in %q", data)
	}
	_ = mem.Save(disabled)
	if redfishbmc.HasAdministrator(open()) {
		t.Error("a disabled administrator counts")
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

// TestTurnedOffWithoutAddress: the opt-out shows while the service waits for an
// address, and the wait goes on once Redfish is on again.
func TestTurnedOffWithoutAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var on atomic.Bool
		on.Store(true)
		waits := 0
		r := newSvcRig(t, func(c *redfishbmc.ServiceConfig, _ *svcRig) {
			c.Enabled = on.Load
			c.WaitAddress = func(ctx context.Context) bool { waits++; <-ctx.Done(); return false }
		})
		r.addAdmin(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := r.run(ctx)
		expect := func(want redfishbmc.State) {
			t.Helper()
			synctest.Wait()
			if r.state() != want {
				t.Errorf("state %q, want %q", r.state(), want)
			}
		}
		expect(redfishbmc.StateNoAddress)
		r.svc.Notify() // another change
		expect(redfishbmc.StateNoAddress)
		if waits != 1 {
			t.Errorf("waited %d times after another change, want the same wait", waits)
		}

		on.Store(false)
		r.svc.Notify()
		expect(redfishbmc.StateDisabled)
		on.Store(true)
		r.svc.Notify()
		expect(redfishbmc.StateNoAddress)

		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
	})
}

// TestTurnedOffDuringCertificates: making the certificates takes seconds. If
// Redfish is switched off meanwhile, no listener opens.
func TestTurnedOffDuringCertificates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var on atomic.Bool
		on.Store(true)
		r := newSvcRig(t, func(c *redfishbmc.ServiceConfig, r *svcRig) {
			c.Enabled = on.Load
			c.Certificates = func() ([]tls.Certificate, error) { on.Store(false); return r.certs, nil }
		})
		r.addAdmin(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := r.run(ctx)
		time.Sleep(time.Minute)
		synctest.Wait()
		if st := r.state(); st != redfishbmc.StateDisabled || len(r.listens) != 0 {
			t.Errorf("state %q, listened on %v", st, r.listens)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
	})
}

// TestFailures: what keeps the service from listening is in its status, Run
// tries again with growing pauses, and serves once the reason is gone.
func TestFailures(t *testing.T) {
	bad := errors.New("no entropy")
	type rig struct {
		broken atomic.Bool
		tries  atomic.Int32
	}
	tests := []struct {
		name string
		fail func(*rig, *redfishbmc.ServiceConfig, *svcRig)
		want string
	}{
		{"certificates", func(f *rig, c *redfishbmc.ServiceConfig, r *svcRig) {
			c.Certificates = func() ([]tls.Certificate, error) {
				f.tries.Add(1)
				if f.broken.Load() {
					return nil, bad
				}
				return r.certs, nil
			}
		}, "no entropy"},
		{"listen", func(f *rig, c *redfishbmc.ServiceConfig, r *svcRig) {
			c.Listen = func(int) (net.Listener, error) {
				f.tries.Add(1)
				if f.broken.Load() {
					return nil, bad
				}
				return r.ln, nil
			}
		}, "no entropy"},
		{"no certificate for the tls config", func(f *rig, c *redfishbmc.ServiceConfig, r *svcRig) {
			c.Certificates = func() ([]tls.Certificate, error) {
				f.tries.Add(1)
				if f.broken.Load() {
					return nil, nil
				}
				return r.certs, nil
			}
		}, "TLS configuration"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var f rig
				f.broken.Store(true)
				r := newSvcRig(t, func(c *redfishbmc.ServiceConfig, r *svcRig) { tt.fail(&f, c, r) })
				r.addAdmin(t)
				ctx, cancel := context.WithCancel(t.Context())
				done := r.run(ctx)
				time.Sleep(time.Hour)
				if st, err := r.svc.Status(); st != redfishbmc.StateFailed || err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Errorf("status %q, %v", st, err)
				}
				if n := f.tries.Load(); n < 12 || n > 20 {
					t.Errorf("%d tries in an hour, want pauses that grow to five minutes", n)
				}
				f.broken.Store(false)
				time.Sleep(5 * time.Minute)
				synctest.Wait()
				if st, err := r.svc.Status(); st != redfishbmc.StateListening || err != nil {
					t.Errorf("status %q, %v after the failure was gone", st, err)
				}
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Errorf("Run = %v", err)
				}
			})
		})
	}
}

// TestFailureKeepsTheBMC: a service that can never serve does not use up the
// restarts of the supervisor, which would end the console with it.
func TestFailureKeepsTheBMC(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newSvcRig(t, func(_ *redfishbmc.ServiceConfig, r *svcRig) { r.certsErr = errors.New("no entropy") })
		r.addAdmin(t)
		var consoleStarts atomic.Int32
		cfg := operator.DefaultConfig()
		cfg.Services = []operator.Service{
			operator.PermanentFunc("redfish", r.svc.Run),
			operator.PermanentFunc("console", func(ctx context.Context) error {
				consoleStarts.Add(1)
				<-ctx.Done()
				return ctx.Err()
			}),
		}
		op, err := operator.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- op.Run(ctx) }()
		time.Sleep(time.Hour)
		select {
		case err := <-done:
			t.Fatalf("the supervisor gave up: %v", err)
		default:
		}
		if n := consoleStarts.Load(); n != 1 {
			t.Errorf("the console was started %d times", n)
		}
		cancel()
		<-done
	})
}

// TestTurnedOff: turning Redfish off closes the listener and the connections
// that are open, and turning it on serves again.
func TestTurnedOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var on atomic.Bool
		on.Store(true)
		var lns []*pipeListener
		r := newSvcRig(t, func(c *redfishbmc.ServiceConfig, _ *svcRig) {
			c.Enabled = on.Load
			c.Listen = func(int) (net.Listener, error) {
				lns = append(lns, newPipeListener())
				return lns[len(lns)-1], nil
			}
		})
		r.addAdmin(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := r.run(ctx)
		synctest.Wait()
		r.ln = lns[0]
		c := r.handshake(t)

		r.svc.Notify() // another change, such as a new account, closes nothing
		synctest.Wait()
		if r.state() != redfishbmc.StateListening {
			t.Fatalf("state %q after a notice", r.state())
		}
		closed := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, c)
			close(closed)
		}()
		on.Store(false)
		r.svc.Notify()
		synctest.Wait()
		if r.state() != redfishbmc.StateDisabled {
			t.Errorf("state %q", r.state())
		}
		if _, err := lns[0].Accept(); !errors.Is(err, net.ErrClosed) {
			t.Errorf("Accept = %v, want the listener closed", err)
		}
		select {
		case <-closed:
		default:
			t.Error("the open connection was kept")
		}

		on.Store(true)
		r.svc.Notify()
		synctest.Wait()
		if len(lns) != 2 || r.state() != redfishbmc.StateListening {
			t.Errorf("%d listeners, state %q after turning it on", len(lns), r.state())
		}
		cancel()
		<-done
	})
}

// handshake returns a new connection after its TLS handshake.
func (r *svcRig) handshake(t *testing.T) *tls.Conn {
	t.Helper()
	c := tls.Client(r.ln.dial(), &tls.Config{
		ServerName: "bmc", RootCAs: r.roots, MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"},
		// synctest's clock starts in 2000, before the certificate.
		Time: func() time.Time { return certsFrom.Add(24 * time.Hour) },
	})
	if err := c.Handshake(); err != nil {
		t.Fatal(err)
	}
	return c
}

// serving runs f with a service that listens, and stops it afterwards.
func serving(t *testing.T, f func(*testing.T, *svcRig)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		r := newSvcRig(t, nil)
		r.addAdmin(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := r.run(ctx)
		synctest.Wait()
		f(t, r)
		time.Sleep(time.Second) // net/http lingers on a connection it refused
		cancel()
		<-done
	})
}

// TestSlowClients: how long a client may hold a connection without a request,
// or with one that it does not finish.
func TestSlowClients(t *testing.T) {
	const get = "GET /redfish/v1/ HTTP/1.1\r\nHost: bmc\r\n"
	send := func(text string) func(*testing.T, *svcRig) net.Conn {
		return func(t *testing.T, r *svcRig) net.Conn {
			c := r.handshake(t)
			if _, err := io.WriteString(c, text); err != nil {
				t.Fatal(err)
			}
			return c
		}
	}
	tests := []struct {
		name string
		do   func(*testing.T, *svcRig) net.Conn
		want time.Duration
	}{
		{"no handshake", func(_ *testing.T, r *svcRig) net.Conn { return r.ln.dial() }, redfishbmc.HeaderTimeout},
		{"no request", send(""), redfishbmc.HeaderTimeout},
		{"unfinished header", send(get), redfishbmc.HeaderTimeout},
		{"unfinished body", send("POST /redfish/v1/SessionService/Sessions HTTP/1.1\r\nHost: bmc\r\nContent-Length: 100\r\n\r\n{"), 30 * time.Second},
		{"idle after a request", send(get + "\r\n"), redfishbmc.IdleTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			serving(t, func(t *testing.T, r *svcRig) {
				start := time.Now()
				c := tt.do(t, r)
				defer c.Close()
				_, _ = io.Copy(io.Discard, c) // until the server closes it
				if took := time.Since(start); took < tt.want || took > tt.want+time.Second {
					t.Errorf("closed after %s, want %s", took, tt.want)
				}
			})
		})
	}
}

func TestHeaderLimit(t *testing.T) {
	serving(t, func(t *testing.T, r *svcRig) {
		for size, want := range map[int]string{8 << 10: "200", 24 << 10: "431"} {
			c := r.handshake(t)
			go func() {
				_, _ = io.WriteString(c, "GET /redfish/v1/ HTTP/1.1\r\nHost: bmc\r\nX-Fill: "+strings.Repeat("x", size)+"\r\n\r\n")
			}()
			status := make([]byte, len("HTTP/1.1 200"))
			if _, err := io.ReadFull(c, status); err != nil || !strings.HasSuffix(string(status), want) {
				t.Errorf("header of %d bytes: %q, %v, want %s", size, status, err, want)
			}
			c.NetConn().Close()
		}
	})
}

// TestDefaultMaxConns: the service has to leave the stack sockets for its own
// listener and for connections that are closing.
func TestDefaultMaxConns(t *testing.T) {
	const stackSockets = 32 // default of core/netstack
	n := redfishbmc.DefaultServiceConfig().MaxConns
	plain := redfishbmc.ServiceConfig{Plain: true}
	_ = plain.Normalize() // it has no handler
	if n != 24 || plain.MaxConns != 2 || n+plain.MaxConns >= stackSockets {
		t.Errorf("MaxConns = %d and %d, want 24 and 2 of the %d sockets", n, plain.MaxConns, stackSockets)
	}
	if plain.Port != 80 {
		t.Errorf("plain port = %d", plain.Port)
	}
}

// TestPlain: a plain service needs no certificates, answers one request per
// connection and gives a silent client 2 s.
func TestPlain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newSvcRig(t, func(c *redfishbmc.ServiceConfig, _ *svcRig) {
			*c = redfishbmc.ServiceConfig{Name: "plain", Plain: true, Accounts: c.Accounts, Listen: c.Listen}
			c.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
		})
		if r.svc.Name() != "plain" {
			t.Errorf("Name = %q", r.svc.Name())
		}
		r.addAdmin(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := r.run(ctx)
		synctest.Wait()

		start := time.Now()
		c := r.ln.dial()
		if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: bmc\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(c) // to the end of the connection
		if err != nil || !strings.HasPrefix(string(got), "HTTP/1.1 418") {
			t.Errorf("answer %q, %v", got, err)
		}
		if d := time.Since(start); d != 0 {
			t.Errorf("the connection was kept for %v after the answer", d)
		}

		start = time.Now()
		_, _ = io.ReadAll(r.ln.dial())
		if d := time.Since(start); d != 2*time.Second {
			t.Errorf("a silent client was kept for %v", d)
		}
		cancel()
		<-done
	})
}

// TestReset: a reset ends the connections and keeps the listener. One that comes
// while nothing is open does nothing later.
func TestReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newSvcRig(t, nil)
		r.svc.Reset()
		r.addAdmin(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := r.run(ctx)
		synctest.Wait()
		c := r.handshake(t)
		closed := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, c)
			close(closed)
		}()
		r.svc.Reset()
		<-closed
		synctest.Wait()
		if len(r.listens) != 1 || r.state() != redfishbmc.StateListening {
			t.Errorf("%d listeners, state %q after a reset", len(r.listens), r.state())
		}
		r.handshake(t)
		cancel()
		<-done
	})
}

// TestSilentClients: as many silent connections as the service takes keep a
// client waiting, but no longer than their handshake may take.
func TestSilentClients(t *testing.T) {
	serving(t, func(t *testing.T, r *svcRig) {
		for range redfishbmc.DefaultServiceConfig().MaxConns {
			c := r.ln.dial()
			defer c.Close()
		}
		start := time.Now()
		c := r.handshake(t)
		defer c.NetConn().Close()
		if took := time.Since(start); took != redfishbmc.HeaderTimeout {
			t.Errorf("a client was served after %s, want %s", took, redfishbmc.HeaderTimeout)
		}
	})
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

// TestALPN checks that the server offers h2 only when net/http has it: a
// client that prefers h2 otherwise negotiates a protocol nobody serves.
func TestALPN(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newSvcRig(t, nil)
		r.addAdmin(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := r.run(ctx)
		synctest.Wait()

		c := tls.Client(r.ln.dial(), &tls.Config{
			ServerName: "bmc", RootCAs: r.roots, MinVersion: tls.VersionTLS13,
			NextProtos: []string{"h2", "http/1.1"},
			Time:       func() time.Time { return certsFrom.Add(24 * time.Hour) },
		})
		if err := c.Handshake(); err != nil {
			t.Fatalf("handshake: %v", err)
		}
		want := "http/1.1"
		if redfishbmc.HTTP2Compiled {
			want = "h2"
		}
		if got := c.ConnectionState().NegotiatedProtocol; got != want {
			t.Errorf("ALPN = %q, want %q", got, want)
		}
		c.Close()
		cancel()
		<-done
	})
}
