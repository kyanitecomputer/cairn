// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"src.kyanite.computer/cairn/pkg/banner"
	"src.kyanite.computer/cairn/pkg/bmcstate"
	"src.kyanite.computer/cairn/pkg/buildinfo"
	"src.kyanite.computer/cairn/pkg/busview"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/facetui"
	"src.kyanite.computer/cairn/pkg/pwprompt"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishunit"
	"src.kyanite.computer/cairn/pkg/weakkeys"
	"src.kyanite.computer/core/auth"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/mgmt"
	"src.kyanite.computer/core/operator"
	"src.kyanite.computer/core/sshd"
	"src.kyanite.computer/core/telemetry"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/core/watchdog"
)

const (
	busDomain = "local"
	sshPort   = 22
	// ramStoreSize is the size of the store of a board without one that works.
	ramStoreSize = 2 << 20
	// heartbeat is how often an idle supervisor loop proves that it lives. It
	// is well below the interval of the watchdog feeder.
	heartbeat = time.Second
)

// The parts of the BMC that report to its state.
const (
	partStore   = "store"
	partBus     = "bus"
	partKeys    = "keys"
	partNetwork = "network"
)

// Main runs the BMC. It does not return on a board.
func Main(cfg Config) {
	s, err := newSystem(cfg)
	if err != nil {
		panic(err) // the configuration is a constant of the board, which a test checks
	}
	s.run(context.Background())
}

// system is a BMC whose parts are open. No service runs before run.
type system struct {
	cfg    Config
	start  time.Time
	logger *telemetry.Logger
	logs   *redfishbmc.Logbook
	tty    io.ReadWriter

	store    *cfgstore.Store
	kept     bool // the store survives a restart
	settings *config.Manager

	bmc    *bmcstate.Machine
	plane  *mgmt.Plane        // nil if the bus did not start
	states *busview.Publisher // nil without a bus

	link    Link // nil without a network
	redfish *redfishunit.Unit
	op      *operator.Operator
}

// newSystem opens the parts. An error is a mistake in the configuration or in
// this package. A part that fails is not one.
func newSystem(cfg Config) (*system, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	s := &system{cfg: cfg, start: time.Now(), tty: cfg.Platform.Console(), logs: redfishbmc.NewLogbook(0)}

	logCfg := telemetry.DefaultConfig()
	logCfg.ServiceName = "cairn"
	logCfg.Console, logCfg.Journal = s.tty, s.logs
	var err error
	if s.logger, err = telemetry.Init(logCfg); err != nil {
		return nil, err
	}
	info := banner.Current(cfg.Board.Manufacturer+" "+cfg.Board.Model, cfg.Platform.Name())
	banner.Header(s.logger.Console(), info)

	storeErr := s.openStore()
	if s.store == nil {
		return nil, storeErr
	}
	s.settings = config.New(s.store, cfg.Defaults)
	slog.LogAttrs(context.Background(), slog.LevelInfo, "system config",
		append([]slog.Attr{slog.String(keys.Component, "cfg")}, s.settings.LogAttrs()...)...)
	busErr := s.startBus()
	if err := s.startState(); err != nil {
		return nil, err
	}
	s.report(partStore, storeErr)
	s.report(partBus, busErr)

	keyErr := s.checkKeys()
	s.report(partKeys, keyErr)
	// Keys that anyone can compute are worse than no network.
	if cfg.Network != nil && keyErr == nil {
		s.report(partNetwork, s.startNetwork())
	} else {
		s.bmc.Up(partNetwork)
	}
	if err := s.newRedfish(); err != nil {
		return nil, err
	}

	banner.System(s.logger.Console(), info)
	if s.op, err = s.newOperator(); err != nil {
		return nil, err
	}
	banner.Services(s.logger.Console(), s.op.Tree())
	return s, nil
}

// run runs the services until ctx ends, or they cannot go on.
func (s *system) run(ctx context.Context) {
	slog.Info("starting the services", "after", time.Since(s.start).Round(time.Millisecond))
	err := s.op.Run(ctx)
	if ctx.Err() != nil {
		return
	}
	slog.Error("the services cannot go on", "err", err)
	s.logger.Flush()
	s.cfg.Platform.Fail(err)
}

// report tells the state of the BMC how a part has started.
func (s *system) report(part string, err error) {
	if err == nil {
		s.bmc.Up(part)
		return
	}
	s.bmc.Raise(bmcstate.Problem{Part: part, Text: err.Error()})
}

// openStore opens the store of the board, or one in RAM in its place and says
// why. Without any, s.store stays nil.
func (s *system) openStore() error {
	var err error
	if s.cfg.Store != nil {
		if s.store, err = s.cfg.Store.Open(); err == nil {
			s.kept = true
			return nil
		}
		err = fmt.Errorf("settings and accounts are lost at a restart: %w", err)
	} else {
		slog.Warn("this board has no store: settings and accounts are lost at a restart", slog.String(keys.Component, partStore))
	}
	var ramErr error
	if s.store, ramErr = cfgstore.OpenRAMPage(ramStoreSize, cfgstore.MaxRAMPageSize); ramErr != nil {
		s.store = nil
		return errors.Join(err, ramErr)
	}
	return err
}

// startBus starts the internal bus. The BMC works without it.
func (s *system) startBus() error {
	pb := auth.NewPolicy().DenySystem()
	busview.Allow(pb)
	policy, err := pb.Build()
	if err != nil {
		return err
	}
	plane, err := mgmt.Start(mgmt.Config{Domain: busDomain, Device: s.cfg.Board.ID, Policy: policy})
	if err != nil {
		return err
	}
	s.plane = plane
	conn, err := plane.ConnectLocal("state", busview.CapPublish)
	if err != nil {
		return err
	}
	s.states, err = busview.NewPublisher(busview.PublisherConfig{
		Conn: conn, Domain: busDomain, Device: s.cfg.Board.ID,
		// It is called only after the machine exists, once the services run.
		Restart: func(r bmcstate.Reason) error { return s.restart(r) },
	})
	return err
}

// startState starts the state of the BMC.
func (s *system) startState() error {
	cfg := bmcstate.DefaultConfig()
	cfg.Parts = []string{partStore, partBus, partKeys, partNetwork}
	cfg.Reset = func(bmcstate.Reason) {
		s.logger.Flush()
		s.cfg.Platform.(Restarter).Restart() // restart lets nothing through without one
	}
	if s.states != nil {
		cfg.Changed = s.states.SetBMC
	}
	var err error
	s.bmc, err = bmcstate.New(cfg)
	return err
}

// canRestart is whether the platform can restart the BMC.
func (s *system) canRestart() bool {
	_, ok := s.cfg.Platform.(Restarter)
	return ok
}

func (s *system) restart(r bmcstate.Reason) error {
	if !s.canRestart() {
		return errNoRestart
	}
	return s.bmc.Restart(r)
}

// checkKeys makes sure that the keys in the store are fit for use.
func (s *system) checkKeys() error {
	if !s.cfg.WeakKeys {
		return nil
	}
	n, err := weakkeys.Remove(s.store)
	if err != nil {
		return fmt.Errorf("predictable keys of an earlier image cannot be deleted, the network stays off: %w", err)
	}
	if n > 0 {
		slog.Warn("keys of an earlier image were predictable and are deleted: the BMC gets new SSH and TLS keys", "count", n)
	}
	return nil
}

func (s *system) startNetwork() error {
	link, err := s.cfg.Network.Start(NetworkConfig{Hostname: s.settings.Hostname(), MAC: s.settings.MgmtMAC()})
	if err != nil {
		return err
	}
	s.link = link
	return nil
}

// newRedfish makes Redfish, the web UI and the accounts. Without a network
// there are only the accounts.
func (s *system) newRedfish() error {
	cfg := redfishunit.DefaultConfig()
	cfg.Cfg, cfg.Store, cfg.Kept = s.settings, s.store, s.kept
	cfg.Entropy = s.cfg.Platform.Entropy
	cfg.WebUI = facetui.Files()
	cfg.Prompt = func(prompt string) (string, error) { return pwprompt.Read(s.tty, s.tty, prompt) }
	cfg.Say = func(line string) { _, _ = io.WriteString(s.tty, line+"\r\n") }
	if s.link != nil {
		p := s.describe()
		cfg.Platform = &p
		cfg.WaitAddress = func(ctx context.Context) bool { return s.link.WaitReady(ctx).IsValid() }
	}
	var err error
	if s.redfish, err = redfishunit.New(cfg); err != nil {
		return err
	}
	if !s.redfish.Identity.HasEnabledAdmin() {
		slog.Warn("no administrator: the network stays closed, create one here with: user add <name> Administrator")
	}
	return nil
}

// describe describes the BMC to Redfish.
func (s *system) describe() redfishbmc.Config {
	c := redfishbmc.DefaultConfig()
	c.Identity = redfishbmc.Identity{Manufacturer: s.cfg.Board.Manufacturer, Model: s.cfg.Board.Model}
	c.ChassisType = s.cfg.Board.Chassis
	c.Firmware = firmware()
	c.Chassis = s.cfg.Host
	c.Network = netView{s.settings, s.link}
	c.Logs = s.logs
	c.Log = func(msg string, args ...any) {
		slog.Info(msg, append(args, slog.String(keys.Component, "redfish"))...)
	}
	if s.canRestart() {
		c.Restart = func() { s.restartNow("redfish") }
	}
	return c
}

// restartNow restarts the BMC for a caller that expects no return. One that is
// refused is logged.
func (s *system) restartNow(source string) {
	if err := s.restart(bmcstate.Reason{Text: "asked for by " + source}); err != nil {
		slog.Warn("restart refused", "err", err)
		return
	}
	select {}
}

// firmware reports the revision of cairn as the version, and every source tree
// of the image as a component.
func firmware() redfishbmc.Firmware {
	var fw redfishbmc.Firmware
	for _, c := range buildinfo.Components() {
		rev := buildinfo.Short(c.Revision)
		fw.Components = append(fw.Components, redfishbmc.Component{Name: c.Name, Revision: rev})
		if c.Name == "cairn" {
			fw.Version = rev
		}
	}
	return fw
}

// netView is the management network as Redfish sees it.
type netView struct {
	settings *config.Manager
	link     Link
}

func (n netView) Hostname() string                   { return n.settings.Hostname() }
func (n netView) Interfaces() []redfishbmc.Interface { return n.link.Interfaces() }

// newOperator collects the services.
func (s *system) newOperator() (*operator.Operator, error) {
	svcs := []operator.Service{operator.Permanent(s.logger)}
	add := func(name string, run func(context.Context) error) {
		svcs = append(svcs, operator.PermanentFunc(name, run))
	}
	for _, p := range s.parts() {
		if p, ok := p.(Services); ok {
			svcs = append(svcs, p.Services()...)
		}
	}
	if t := s.cfg.Platform.Watchdog(); t != nil {
		// It is fed only while the supervisor loop goes round.
		feeder, err := watchdog.New(watchdog.Config{Timer: t, Pulse: watchdog.PulseFunc(func() uint64 { return s.op.Ticks() })})
		if err != nil {
			return nil, err
		}
		svcs = append(svcs, operator.Permanent(feeder))
	}
	add("state", s.bmc.Run)
	if s.plane != nil {
		svcs = append(svcs, operator.Permanent(s.plane.Service()))
	}
	if s.states != nil {
		add("state-bus", s.states.Run)
	}
	local, err := s.newShell(true)
	if err != nil {
		return nil, err
	}
	add("console", func(context.Context) error { local.Run(s.tty); return nil })
	if s.redfish.Eraser != nil {
		add("eraser", s.redfish.Eraser.Run)
	}
	if s.redfish.Service != nil {
		add("redfish", s.redfish.Service.Run)
	}
	if s.redfish.Redirect != nil {
		add("http-redirect", s.redfish.Redirect.Run)
	}
	if s.link != nil {
		if err := s.cfg.Platform.Entropy(); err != nil {
			slog.Error("no random numbers for keys: SSH stays off", "err", err)
		} else {
			add("ssh", s.runSSH)
		}
	}

	cfg := operator.DefaultConfig()
	cfg.Name = "cairn"
	cfg.MemoryLimit = s.cfg.Platform.MemoryLimit()
	cfg.Supervise.Heartbeat = heartbeat
	cfg.Services = svcs
	return operator.New(cfg)
}

// parts are the parts of the board that may have services and commands.
func (s *system) parts() []any {
	ps := []any{s.cfg.Platform}
	if s.cfg.Store != nil {
		ps = append(ps, s.cfg.Store)
	}
	if s.link != nil {
		ps = append(ps, s.link)
	}
	if s.cfg.Host != nil {
		ps = append(ps, s.cfg.Host)
	}
	return ps
}

// runSSH serves the console over SSH to administrators. The port opens only
// once there is one. The host keys wait for the network, as making them takes a
// while.
func (s *system) runSSH(ctx context.Context) error {
	if !s.link.WaitReady(ctx).IsValid() {
		return ctx.Err()
	}
	srv, err := sshd.New(s.store, s.redfish.Identity, func(rw io.ReadWriter) {
		// A shell per session, as it has the line and the history.
		sh, err := s.newShell(false)
		if err != nil {
			slog.Error("ssh: no console", "err", err)
			return
		}
		sh.Run(rw)
	})
	if err != nil {
		return err
	}
	return srv.ListenAndServe(ctx, sshPort)
}
