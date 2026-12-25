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
	"time"

	"src.kyanite.computer/cairn/pkg/banner"
	"src.kyanite.computer/cairn/pkg/bmccmd"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/facetui"
	"src.kyanite.computer/cairn/pkg/pwprompt"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
	"src.kyanite.computer/cairn/pkg/redfishunit"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/supervise"
	"src.kyanite.computer/core/telemetry"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/redfish/auth"

	"src.kyanite.computer/core/operator"
)

const (
	// storeSize is the size of the RAM store, as on the board's fallback.
	storeSize = 2 * 1024 * 1024
	// supervisorHeartbeat is how often an idle supervisor loop proves that
	// it lives.
	supervisorHeartbeat = time.Second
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

// Sim is a Cairn that runs on the host: the wiring of the MJ11-EC1 BMC with
// the board replaced by the fake of redfishtest, a RAM store, sockets of the
// host and the console on the terminal.
type Sim struct {
	cfg    Config
	board  *redfishtest.Board
	logger *telemetry.Logger
	op     *operator.Operator
	unit   *redfishunit.Unit
	certs  certStore

	mu     sync.Mutex
	cancel context.CancelFunc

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
	s := &Sim{cfg: cfg, board: redfishtest.New(), ready: make(chan struct{})}
	start := time.Now()

	logCfg := telemetry.DefaultConfig()
	logCfg.ServiceName = "cairn"
	logCfg.Journal = s.board.Logs
	logCfg.Console = cfg.Out
	var err error
	if s.logger, err = telemetry.Init(logCfg); err != nil {
		return nil, err
	}
	out := s.logger.Console()
	fmt.Fprintf(out, "\n%s\nhost simulation of the Gigabyte MJ11-EC1 BMC\n\n", banner.Title)

	store, err := openStore()
	if err != nil {
		return nil, err
	}
	sysCfg := config.New(store, simDefaults)
	slog.LogAttrs(context.Background(), slog.LevelInfo, "system config",
		append([]slog.Attr{slog.String(keys.Component, "cfg")}, sysCfg.LogAttrs()...)...)

	s.certs = certStore{dir: cfg.CacheDir}
	plat := s.board.Config()
	plat.Network = netView{cfg: sysCfg, ports: s.board.Net.Ports}
	if port != 0 {
		plat.HTTPSPort = port
	}
	ucfg := redfishunit.DefaultConfig()
	ucfg.Cfg, ucfg.Store = sysCfg, store
	ucfg.Platform = &plat
	ucfg.Hosts = func() []string { return []string{"localhost", "127.0.0.1", "::1"} }
	ucfg.Listen, ucfg.Port = s.listen, port
	ucfg.WebUI, ucfg.NoRedirect = facetui.Files(), true
	ucfg.Prompt = func(prompt string) (string, error) { return pwprompt.Read(cfg.In, cfg.Out, prompt) }
	ucfg.Say = func(line string) { fmt.Fprintf(cfg.Out, "%s\r\n", line) }
	if cfg.CacheDir != "" {
		ucfg.Certs = s.certs
	}
	if cfg.AllowClassical {
		ucfg.TLSLevel = 1
	}
	if s.unit, err = redfishunit.New(ucfg); err != nil {
		return nil, err
	}
	if cfg.Admin != "" {
		if err := s.seedAdmin(); err != nil {
			return nil, err
		}
	}

	shcfg := bmccmd.DefaultConfig()
	shcfg.Cfg, shcfg.Chassis = sysCfg, s.board.Chassis
	shcfg.Sections = []bmccmd.Section{
		bmccmd.System(func() bmccmd.SystemInfo {
			return bmccmd.SystemInfo{
				Hostname: sysCfg.Hostname(),
				Chassis:  s.board.Chassis,
				Boot:     "#1, reset by power-on (simulated)",
				Start:    start,
			}
		}),
		bmccmd.Tree(func() supervise.Tree { return s.op.Tree() }),
		{Name: "net", Help: "management ports", Text: func() string { return netText(s.board.Net) }},
	}
	shcfg.Commands = append([]console.Command{storeCmd(store)}, s.unit.Commands()...)
	shcfg.Reset = s.reboot
	sh, err := bmccmd.NewShell(shcfg)
	if err != nil {
		return nil, err
	}

	opCfg := operator.DefaultConfig()
	opCfg.Name = "cairn"
	opCfg.Supervise.Heartbeat = supervisorHeartbeat
	opCfg.Services = []operator.Service{
		operator.Permanent(s.logger),
		operator.PermanentFunc("console", func(ctx context.Context) error {
			go sh.Run(readWriter{cfg.In, cfg.Out})
			<-ctx.Done()
			return nil
		}),
		operator.PermanentFunc("redfish", s.unit.Service.Run),
	}
	if s.op, err = operator.New(opCfg); err != nil {
		return nil, err
	}
	banner.Services(out, s.op.Tree())
	return s, nil
}

// openStore opens the RAM store, the one place that decides its page size: the
// largest, so that an account with its SSH keys fits one.
func openStore() (*cfgstore.Store, error) {
	return cfgstore.OpenRAMPage(storeSize, cfgstore.MaxRAMPageSize)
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
func (s *Sim) seedAdmin() error {
	pw, err := s.cfg.Password()
	if err != nil {
		return fmt.Errorf("sim: password of %s: %w", s.cfg.Admin, err)
	}
	req := auth.NewAccount{UserName: s.cfg.Admin, Password: pw, RoleID: auth.Administrator}
	if err := s.unit.Accounts.CreateAccount(context.Background(), req); err != nil {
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

// reboot ends the simulator: there is no board to restart, and the RAM store
// would not survive it.
func (s *Sim) reboot() {
	slog.Info("reboot: the simulator exits", slog.String(keys.Component, "sim"))
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	select {}
}

// Run supervises the services until ctx ends or the console asks for a
// reboot. It returns nil then.
func (s *Sim) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
	slog.Info("all services started")
	if err := s.op.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// readWriter joins the two halves of the console.
type readWriter struct {
	io.Reader
	io.Writer
}

// netView is the management network as the Redfish service sees it: the
// ports of the fake board with the host name of the configuration.
type netView struct {
	cfg   *config.Manager
	ports []redfishbmc.Interface
}

func (n netView) Hostname() string                   { return n.cfg.Hostname() }
func (n netView) Interfaces() []redfishbmc.Interface { return n.ports }
