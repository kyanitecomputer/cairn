// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/redfish/auth"
	"src.kyanite.computer/redfish/gen"
)

// simDefaults is the factory configuration of the MJ11-EC1 BMC, with the MAC
// of the fake network of redfishtest.
var simDefaults = config.Defaults{
	Hostname: "mj11-ec1-bmc",
	MgmtIP:   netip.MustParsePrefix("192.168.0.2/24"),
	MgmtMAC:  [6]byte{0x02, 0x00, 0x00, 0x12, 0x34, 0x56},
	WebUIOn:  true, // off on the board; a build without the files has none
}

// Errors returned by [Config.Normalize].
var (
	ErrNoPassword = errors.New("sim: -admin needs a password")
	ErrBadListen  = errors.New("sim: bad listen address")
)

// Config configures a [Sim].
type Config struct {
	// Listen is the address of the HTTPS listener. Default 127.0.0.1:8443.
	Listen string
	// CacheDir keeps the device certificates between runs, so that a
	// browser exception survives a restart. Default cairn-sim in the user
	// cache directory.
	CacheDir string
	// Admin names the Administrator that exists from the start. Empty
	// creates none: the account is made on the console, as on the board.
	Admin string
	// Password returns the password of Admin.
	Password func() (string, error)
	// AllowClassical also admits clients without a hybrid post-quantum key
	// exchange.
	AllowClassical bool
	// In and Out are the console. Default the standard input and output.
	In  io.Reader
	Out io.Writer
}

// DefaultConfig returns a configuration with the defaults.
func DefaultConfig() Config {
	var c Config
	_ = c.Normalize()
	return c
}

// Normalize fills unset fields with their defaults and reports whether the
// configuration is usable.
func (c *Config) Normalize() error {
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8443"
	}
	if c.CacheDir == "" {
		if dir, err := os.UserCacheDir(); err == nil {
			c.CacheDir = filepath.Join(dir, "cairn-sim")
		}
	}
	if c.In == nil {
		c.In = os.Stdin
	}
	if c.Out == nil {
		c.Out = os.Stdout
	}
	if _, err := listenPort(c.Listen); err != nil {
		return fmt.Errorf("%w: %w", ErrBadListen, err)
	}
	if c.Admin != "" && c.Password == nil {
		return ErrNoPassword
	}
	return nil
}

// Sim is a Cairn that runs on the host: the shared BMC of package cairn on a
// board whose parts are the fakes of redfishtest, without a store, with sockets of
// the host and the console on the terminal.
type Sim struct {
	cfg   Config
	bmc   *cairn.BMC
	certs certStore

	mu     sync.Mutex
	cancel context.CancelFunc
	err    error // why the services could not go on

	addr  net.Addr
	ready chan struct{}
	once  sync.Once
}

// New builds the simulator and creates the administrator of cfg. It opens no
// socket.
func New(cfg Config) (*Sim, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	port, _ := listenPort(cfg.Listen)
	var password string
	if cfg.Admin != "" {
		var err error
		if password, err = cfg.Password(); err != nil {
			return nil, fmt.Errorf("sim: password of %s: %w", cfg.Admin, err)
		}
	}
	s := &Sim{cfg: cfg, certs: certStore{dir: cfg.CacheDir}, ready: make(chan struct{})}
	fake := redfishtest.New()
	board := cairn.Config{
		Board:      cairn.Board{ID: "sim", Manufacturer: "Gigabyte", Model: "MJ11-EC1 (simulated)", Chassis: gen.ChassisTypeRackMount},
		Defaults:   simDefaults,
		Platform:   (*platform)(s),
		Identity:   identity{},
		Network:    network{fake.Net.Ports},
		Host:       cairn.Host{Lines: &host{}},
		Control:    simSensors(),
		Indicators: lights{},
		Ports: cairn.Ports{
			HTTPS: port, Listen: s.listen,
			NoRedirect: true, NoSSH: true,
			Hosts: func() []string { return []string{"localhost", "127.0.0.1", "::1"} },
		},
	}
	if cfg.CacheDir != "" {
		board.Ports.Certs = s.certs
	}
	if cfg.AllowClassical {
		board.Ports.TLSLevel = 1
	}
	var err error
	if s.bmc, err = cairn.New(board); err != nil {
		return nil, err
	}
	if cfg.Admin != "" {
		if err := s.seedAdmin(password); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// listenPort returns the port of a listen address. Port 0, for a port that
// the system picks, is as good as any for the service.
func listenPort(addr string) (int, error) {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 0 || n > 65535 {
		return 0, fmt.Errorf("bad port %q", p)
	}
	return n, nil
}

// seedAdmin creates the administrator of the configuration.
func (s *Sim) seedAdmin(password string) error {
	req := auth.NewAccount{UserName: s.cfg.Admin, Password: password, RoleID: auth.Administrator}
	if err := s.bmc.Accounts().CreateAccount(context.Background(), req); err != nil {
		return fmt.Errorf("sim: administrator %s: %w", s.cfg.Admin, err)
	}
	slog.Info("administrator created", slog.String(keys.Component, "sim"), "user", s.cfg.Admin)
	return nil
}

// listen opens the HTTPS listener and tells that the sim is ready for clients.
func (s *Sim) listen(int) (net.Listener, error) {
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return nil, err
	}
	s.once.Do(func() {
		s.addr = ln.Addr()
		close(s.ready)
	})
	slog.Info("listening on the host", slog.String(keys.Component, "sim"), "addr", ln.Addr().String())
	return ln, nil
}

// Ready is closed once the HTTPS listener is open.
func (s *Sim) Ready() <-chan struct{} { return s.ready }

// Addr is the address of the HTTPS listener, once it is [Sim.Ready].
func (s *Sim) Addr() net.Addr { return s.addr }

// CertDir is where the device certificates are cached, empty if they are not.
func (s *Sim) CertDir() string { return s.certs.dir }

// Run supervises the services until ctx ends or somebody asks for a restart. It
// returns nil then.
func (s *Sim) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
	s.bmc.Run(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}
