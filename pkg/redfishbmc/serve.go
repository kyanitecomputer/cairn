// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"src.kyanite.computer/core/cryptopolicy"
	"src.kyanite.computer/core/pqtls"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/redfish/auth"
)

// State is what the [Service] is waiting for or doing.
type State string

// The states of the service, in the order it goes through them.
const (
	// StateDisabled means the configuration opts out of Redfish, so no
	// listener is open whatever accounts exist.
	StateDisabled State = "disabled by configuration"
	// StateNoAdmin means no listener is open because no enabled
	// Administrator account exists.
	StateNoAdmin State = "waiting for an administrator account"
	// StateNoAddress means the management network has no address yet.
	StateNoAddress State = "waiting for a network address"
	// StateCertificates means the TLS certificates are being made or loaded.
	StateCertificates State = "preparing the TLS certificates"
	// StateListening means HTTPS is served.
	StateListening State = "listening"
	// StateFailed means the service could not start or stopped, for the
	// reason that Status returns, and tries again after a pause.
	StateFailed State = "failed"
)

// IdleTimeout is how long a connection may sit unused before the service
// closes it.
const IdleTimeout = 30 * time.Second

// HeaderTimeout is how long a new connection may take for the TLS handshake,
// and then again for the header of its first request. It bounds how long
// clients that connect and say nothing keep others out.
const HeaderTimeout = 5 * time.Second

// maxHeader is what a request header may hold, to which net/http adds 4 KiB.
const maxHeader = 16 << 10

// A service that cannot serve tries again after firstRetry, then after twice the
// pause each time, up to maxRetry.
const (
	firstRetry = 5 * time.Second
	maxRetry   = 5 * time.Minute
)

// ServiceConfig configures a [Service].
type ServiceConfig struct {
	// Handler is the Redfish API.
	Handler http.Handler
	// Enabled tells whether Redfish is on, the opt-out of a deployment that
	// does not want it. It is asked before the listener opens and at every
	// Notify: when it says no, the listener and its connections are closed.
	// Default: always on.
	Enabled func() bool
	// Accounts is the account database. The listener opens only while it
	// holds an enabled Administrator.
	Accounts auth.AccountStore
	// Certificates returns the certificates to serve with, called when the
	// listener is about to open.
	Certificates func() ([]tls.Certificate, error)
	// WaitAddress blocks until the management network has an address, and
	// returns false if ctx ended first. Nil does not wait.
	WaitAddress func(ctx context.Context) bool
	// Listen opens the listener. Default net.Listen on the port, on every
	// address.
	Listen func(port int) (net.Listener, error)
	// Port is the TCP port. Default 443.
	Port int
	// TLS selects the key exchange groups and the key types; the defaults
	// of pqtls when zero.
	TLS pqtls.Config
	// TLSLevel is the pqtls policy level the listener starts at: 0, the
	// default, is the strictest, and a higher one also admits the classical
	// groups of the later tiers of TLS.
	TLSLevel cryptopolicy.Level
	// Poll is how often the service looks for an administrator, in case
	// nobody told it with Notify. Default 2 s.
	Poll time.Duration
	// MaxConns bounds the open connections, idle ones included, which
	// clients keep for [IdleTimeout]; Accept waits while it is reached. It has
	// to be less than the sockets the network stack has, 32 by default in
	// core/netstack: the next client then waits for a free place, for which
	// [HeaderTimeout] and [IdleTimeout] provide, where the stack without a
	// socket refuses it. Default 24.
	MaxConns int
}

// Errors returned by [ServiceConfig.Normalize].
var (
	ErrNoHandler = errors.New("redfishbmc: no handler")
	ErrNoAccount = errors.New("redfishbmc: no account database")
	ErrNoCerts   = errors.New("redfishbmc: no certificate source")
)

// DefaultServiceConfig returns a configuration with the defaults, for the
// caller to fill in the handler, accounts and certificates.
func DefaultServiceConfig() ServiceConfig {
	var c ServiceConfig
	_ = c.Normalize()
	return c
}

// Normalize fills unset fields with their defaults and reports whether the
// configuration is usable.
func (c *ServiceConfig) Normalize() error {
	if c.Port == 0 {
		c.Port = 443
	}
	if c.Poll == 0 {
		c.Poll = 2 * time.Second
	}
	if c.MaxConns == 0 {
		c.MaxConns = 24
	}
	if c.Enabled == nil {
		c.Enabled = func() bool { return true }
	}
	if c.Listen == nil {
		c.Listen = func(port int) (net.Listener, error) { return net.Listen("tcp", fmt.Sprintf(":%d", port)) }
	}
	c.TLS.Normalize()
	switch {
	case c.Handler == nil:
		return ErrNoHandler
	case c.Accounts == nil:
		return ErrNoAccount
	case c.Certificates == nil:
		return ErrNoCerts
	case c.Port < 1 || c.Port > 65535:
		return fmt.Errorf("%w: %d", ErrBadPort, c.Port)
	case c.Poll < 0 || c.MaxConns < 1:
		return errors.New("redfishbmc: bad service limits")
	}
	return nil
}

// Service listens for HTTPS once the BMC may be managed over the network:
// when Redfish is enabled, an administrator account exists and the network
// has an address. Until then it opens no socket at all, so that a BMC that was
// never set up offers nothing to the network.
type Service struct {
	cfg  ServiceConfig
	wake chan struct{}

	mu    sync.Mutex
	state State
	err   error
}

// NewService returns a service for cfg, which it normalizes first.
func NewService(cfg ServiceConfig) (*Service, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return &Service{cfg: cfg, wake: make(chan struct{}, 1), state: StateNoAdmin}, nil
}

// Name implements the name of an operator service.
func (s *Service) Name() string { return "redfish" }

// Notify tells the service that the accounts or the opt-out changed, so that it
// need not wait for its next look. It never blocks.
func (s *Service) Notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Status returns the state of the service and, for [StateFailed], why.
func (s *Service) Status() (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state, s.err
}

func (s *Service) set(st State, err error) {
	s.mu.Lock()
	s.state, s.err = st, err
	s.mu.Unlock()
}

// HasAdministrator reports whether a can be used to log in as an
// Administrator.
func HasAdministrator(a auth.AccountStore) bool {
	for _, acc := range a.List() {
		if acc.Enabled && acc.RoleID == auth.Administrator {
			return true
		}
	}
	return false
}

// Run serves whenever Redfish is enabled and there are an administrator and an
// address, until ctx ends. It returns for no other reason: what keeps it from
// serving, such as a random number generator that is not fit to make keys, may
// be there at every boot, and a service that keeps failing takes the
// supervisor down, and with it the console that is needed to look into it.
// [Service.Status] has the reason, and Run tries again after a pause.
func (s *Service) Run(ctx context.Context) error {
	log := slog.With(slog.String(keys.Component, "redfish"))
	pause := firstRetry
	for ctx.Err() == nil {
		served, err := s.serve(ctx, log)
		if served {
			pause = firstRetry
		}
		if err == nil || ctx.Err() != nil {
			continue
		}
		s.set(StateFailed, err)
		log.Error("not serving Redfish", "err", err, "retry_in", pause)
		s.sleep(ctx, pause)
		pause = min(2*pause, maxRetry)
	}
	return ctx.Err()
}

// sleep waits for d, a notice or the end of ctx.
func (s *Service) sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-s.wake:
	case <-t.C:
	}
}

// serve waits for the opt-in, an administrator and an address, opens the
// listener and serves until Redfish is disabled, the server fails or ctx ends.
// served tells whether it got as far as listening.
func (s *Service) serve(ctx context.Context, log *slog.Logger) (served bool, err error) {
	for {
		st, wait := s.waitingFor()
		if !wait {
			break
		}
		s.set(st, nil)
		s.sleep(ctx, s.cfg.Poll)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
	}
	s.set(StateNoAddress, nil)
	if !s.waitAddress(ctx) {
		return false, ctx.Err()
	}
	s.set(StateCertificates, nil)
	certs, err := s.cfg.Certificates()
	if err != nil {
		return false, fmt.Errorf("TLS certificates: %w", err)
	}
	tlsSrv, err := pqtls.New(s.cfg.TLS, certs...)
	if err == nil {
		err = tlsSrv.SetLevel(s.cfg.TLSLevel)
	}
	if err != nil {
		return false, fmt.Errorf("TLS configuration: %w", err)
	}
	if _, wait := s.waitingFor(); wait {
		return false, nil // that changed while the keys were made
	}
	ln, err := s.cfg.Listen(s.cfg.Port)
	if err != nil {
		return false, fmt.Errorf("listen: %w", err)
	}
	ln = limit(ln, s.cfg.MaxConns)
	srv := &http.Server{
		Handler:           s.cfg.Handler,
		TLSConfig:         tlsSrv.Config(),
		ReadHeaderTimeout: HeaderTimeout,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      time.Minute,
		IdleTimeout:       IdleTimeout,
		MaxHeaderBytes:    maxHeader,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelDebug),
	}
	if !http2Compiled {
		// Until golang/go#84268: the server offers h2 in ALPN even when
		// the build left HTTP/2 out, and h2 clients then hang.
		srv.Protocols = new(http.Protocols)
		srv.Protocols.SetHTTP1(true)
	}
	s.set(StateListening, nil)
	log.Info("serving Redfish over HTTPS", "port", s.cfg.Port)

	stop := make(chan struct{})
	var watch sync.WaitGroup
	watch.Go(func() {
		for {
			select {
			case <-ctx.Done():
			case <-stop:
				return
			case <-s.wake:
				if s.cfg.Enabled() {
					continue
				}
				log.Info("Redfish was disabled, closing the listener and its connections")
			}
			_ = srv.Close()
			return
		}
	})
	err = srv.ServeTLS(ln, "", "")
	close(stop)
	watch.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return true, nil
	}
	return true, fmt.Errorf("server stopped: %w", err)
}

// waitAddress waits for an address. It returns false if ctx ended first, or if
// something else is missing again, such as the opt-in.
func (s *Service) waitAddress(ctx context.Context) bool {
	if s.cfg.WaitAddress == nil {
		return true
	}
	ctx, cancel := context.WithCancel(ctx)
	var watch sync.WaitGroup
	watch.Go(func() {
		for ctx.Err() == nil {
			s.sleep(ctx, s.cfg.Poll)
			if _, wait := s.waitingFor(); wait {
				cancel()
			}
		}
	})
	ok := s.cfg.WaitAddress(ctx)
	cancel()
	watch.Wait()
	return ok
}

// waitingFor returns what the service waits for before it may listen, and
// whether it waits at all.
func (s *Service) waitingFor() (State, bool) {
	switch {
	case !s.cfg.Enabled():
		return StateDisabled, true
	case !HasAdministrator(s.cfg.Accounts):
		return StateNoAdmin, true
	}
	return "", false
}

// limit wraps ln so that at most n connections are open: Accept waits for
// one to close before taking another, or for the listener to close.
func limit(ln net.Listener, n int) net.Listener {
	return &limitListener{Listener: ln, sem: make(chan struct{}, n), done: make(chan struct{})}
}

type limitListener struct {
	net.Listener
	sem       chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case l.sem <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitConn{Conn: c, release: sync.OnceFunc(func() { <-l.sem })}, nil
}

func (l *limitListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type limitConn struct {
	net.Conn
	release func()
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.release()
	return err
}
