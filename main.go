// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"src.kyanite.computer/cairn/pkg/banner"
	"src.kyanite.computer/cairn/pkg/bmcstate"
	"src.kyanite.computer/cairn/pkg/buildinfo"
	"src.kyanite.computer/cairn/pkg/busview"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/consolebus"
	"src.kyanite.computer/cairn/pkg/facetui"
	"src.kyanite.computer/cairn/pkg/hostpower"
	"src.kyanite.computer/cairn/pkg/indicator"
	"src.kyanite.computer/cairn/pkg/panel"
	"src.kyanite.computer/cairn/pkg/pwprompt"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishunit"
	"src.kyanite.computer/cairn/pkg/restore"
	"src.kyanite.computer/cairn/pkg/sensor"
	"src.kyanite.computer/cairn/pkg/weakkeys"
	"src.kyanite.computer/core/auth"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/mgmt"
	"src.kyanite.computer/core/operator"
	"src.kyanite.computer/core/sshd"
	"src.kyanite.computer/core/telemetry"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/core/watchdog"
	rfauth "src.kyanite.computer/redfish/auth"
)

const (
	busDomain   = "local"
	sshPort     = 22
	hostSSHPort = 2200 // as on other BMCs
	// ramStoreSize is the size of the store of a board without one that works.
	ramStoreSize = 2 << 20
	// heartbeat is how often an idle supervisor loop proves that it lives. It
	// is well below the interval of the watchdog feeder.
	heartbeat = time.Second
)

// The clients of the internal bus.
const (
	clientConsole = "console"
	clientRedfish = "redfish"
	clientSensors = "sensors"
	clientPanel   = "panel"
	clientLEDs    = "leds"
	clientRestore = "restore"
	clientHostSSH = "hostssh"
)

// The parts of the BMC that report to its state.
const (
	partIdentity = "identity"
	partStore    = "store"
	partBus      = "bus"
	partKeys     = "keys"
	partNetwork  = "network"
	partSensors  = "sensors"
	partHost     = "host"
	partHostTTY  = "host console"
	partLEDs     = "LEDs"
)

// Main runs the BMC. It does not return on a board.
func Main(cfg Config) {
	b, err := New(cfg)
	if err != nil {
		panic(err) // the configuration is a constant of the board, which a test checks
	}
	b.Run(context.Background())
}

// BMC is a BMC whose parts are open. No service runs before [BMC.Run].
type BMC struct {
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
	// What the console and Redfish know and ask for, nil without a bus.
	console, web *busview.View
	measure      *busview.View // what the sensors know of the host
	leds         *busview.View // what the LEDs show

	host    *hostpower.Machine // nil without a host
	hostTTY *hostTTY           // nil if the BMC does not have its serial console
	sshKeys sync.Mutex         // held while an SSH server looks for its host keys
	panel   *panel.Service     // nil if the BMC does not handle the front panel

	indicators *indicator.Service // nil without LEDs

	restorer    *restore.Service // nil if the BMC cannot switch the host on
	restoreView *busview.View

	link    Link // nil without a network
	sensors []*sensor.Monitor
	loops   []fanLoop
	feeder  *watchdog.Feeder // nil without a watchdog
	redfish *redfishunit.Unit
	op      *operator.Operator
}

// New opens the parts. An error is a mistake in the configuration or in this
// package. A part that fails is not one. A board uses [Main].
func New(cfg Config) (*BMC, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	b := &BMC{cfg: cfg, start: time.Now(), tty: cfg.Platform.Console(), logs: redfishbmc.NewLogbook(0)}
	starter, _ := cfg.Platform.(Starter)
	if starter != nil {
		starter.Start()
	}

	logCfg := telemetry.DefaultConfig()
	logCfg.ServiceName = "cairn"
	logCfg.Console, logCfg.Journal = b.tty, b.logs
	var err error
	if b.logger, err = telemetry.Init(logCfg); err != nil {
		return nil, err
	}
	info := banner.Current(cfg.Board.Manufacturer+" "+cfg.Board.Model, cfg.Platform.Name())
	banner.Header(b.logger.Console(), info)
	if starter != nil {
		starter.Report(b.logger.Console())
	}

	facts, identityErr := b.identify()
	storeErr := b.openStore()
	if b.store == nil {
		return nil, storeErr
	}
	defaults := cfg.Defaults
	if facts.MAC != ([6]byte{}) {
		defaults.MgmtMAC = facts.MAC
	}
	defaults.Host = cfg.Host.Lines != nil
	b.settings = config.New(b.store, defaults)
	slog.LogAttrs(context.Background(), slog.LevelInfo, "system config",
		append([]slog.Attr{slog.String(keys.Component, "cfg")}, b.settings.LogAttrs()...)...)
	busErr := b.startBus()
	if err := b.startState(); err != nil {
		return nil, err
	}
	b.report(partIdentity, identityErr)
	b.report(partStore, storeErr)
	b.report(partBus, busErr)
	b.report(partHost, b.startHost())
	b.report(partHostTTY, b.startHostConsole())
	b.report(partSensors, b.startSensors())
	b.report(partLEDs, b.startIndicators())

	keyErr := b.checkKeys()
	b.report(partKeys, errors.Join(keyErr, b.cfg.Platform.Entropy()))
	// Keys that anyone can compute are worse than no network.
	if cfg.Network != nil && keyErr == nil {
		b.report(partNetwork, b.startNetwork(facts))
	} else {
		b.bmc.Up(partNetwork)
	}
	if err := b.newRedfish(facts); err != nil {
		return nil, err
	}

	banner.System(b.logger.Console(), info)
	if b.op, err = b.newOperator(); err != nil {
		return nil, err
	}
	banner.Services(b.logger.Console(), b.op.Tree())
	return b, nil
}

// Accounts are the accounts of the BMC.
func (b *BMC) Accounts() rfauth.AccountStore { return b.redfish.Accounts }

// Run runs the services until ctx ends, or they cannot go on.
func (b *BMC) Run(ctx context.Context) {
	if !b.redfish.Identity.HasEnabledAdmin() {
		slog.Warn("no administrator: the network stays closed, create one here with: user add <name> Administrator")
	}
	slog.Info("starting the services", "after", time.Since(b.start).Round(time.Millisecond))
	err := b.op.Run(ctx)
	if ctx.Err() != nil {
		return
	}
	slog.Error("the services cannot go on", "err", err)
	b.logger.Flush()
	b.cfg.Platform.Fail(err)
}

// report tells the state of the BMC how a part has started.
func (b *BMC) report(part string, err error) {
	if err == nil {
		b.bmc.Up(part)
		return
	}
	b.bmc.Raise(bmcstate.Problem{Part: part, Text: err.Error()})
}

// identify reads what this unit says about itself. The chip fills in what the
// unit does not tell.
func (b *BMC) identify() (Facts, error) {
	var f Facts
	var err error
	if b.cfg.Identity != nil {
		f, err = b.cfg.Identity.Read()
	}
	if u, ok := b.cfg.Platform.(Unique); ok && f.MAC == ([6]byte{}) {
		if f.MAC, ok = u.MAC(); !ok {
			slog.Warn("neither the board nor its chip has an address, using one that others may have")
			return f, err
		}
	}
	if f.Unique == "" && f.MAC != ([6]byte{}) {
		// Not the address in use, which can be changed.
		f.Unique = hex.EncodeToString(f.MAC[:])
	}
	return f, err
}

// openStore opens the store of the board, or one in RAM in its place and says
// why. Without any, b.store stays nil.
func (b *BMC) openStore() error {
	var err error
	if b.cfg.Store != nil {
		if b.store, err = b.cfg.Store.Open(); err == nil {
			b.kept = true
			return nil
		}
		err = fmt.Errorf("settings and accounts are lost at a restart: %w", err)
	} else {
		slog.Warn("this board has no store: settings and accounts are lost at a restart", slog.String(keys.Component, partStore))
	}
	var ramErr error
	if b.store, ramErr = cfgstore.OpenRAMPage(ramStoreSize, cfgstore.MaxRAMPageSize); ramErr != nil {
		b.store = nil
		return errors.Join(err, ramErr)
	}
	return err
}

// startBus starts the internal bus. The BMC works without it.
func (b *BMC) startBus() error {
	pb := auth.NewPolicy().DenySystem()
	busview.Allow(pb, clientConsole, clientRedfish, clientSensors, clientPanel, clientLEDs, clientRestore)
	consolebus.Allow(pb, clientHostSSH)
	policy, err := pb.Build()
	if err != nil {
		return err
	}
	plane, err := mgmt.Start(mgmt.Config{Domain: busDomain, Device: b.cfg.Board.ID, Policy: policy})
	if err != nil {
		return err
	}
	b.plane = plane
	conn, err := plane.ConnectLocal("state", busview.CapPublish)
	if err != nil {
		return err
	}
	b.states, err = busview.NewPublisher(busview.PublisherConfig{
		Conn: conn, Domain: busDomain, Device: b.cfg.Board.ID,
		// They are called only once the services run, when all of it exists.
		Sensors: b.readings,
		Fans:    b.fans,
		Power:   b.power,
		Restart: func(r bmcstate.Reason) error { return b.restart(r) },

		Location: b.setLocation,
	})
	if err != nil {
		return err
	}
	if b.measure, err = b.newView(clientSensors); err != nil {
		return err
	}
	if b.leds, err = b.newView(clientLEDs); err != nil {
		return err
	}
	if b.console, err = b.newView(clientConsole, busview.CapPower, busview.CapRestart, busview.CapLocation); err != nil {
		return err
	}
	b.web, err = b.newView(clientRedfish, busview.CapPower, busview.CapRestart, busview.CapLocation)
	return err
}

// newView connects a client to the bus, which may do no more than read and rights.
func (b *BMC) newView(client string, rights ...auth.Capability) (*busview.View, error) {
	conn, err := b.plane.ConnectLocal(client, append(rights, busview.CapRead)...)
	if err != nil {
		return nil, err
	}
	return busview.NewView(busview.ViewConfig{Conn: conn, Domain: busDomain, Device: b.cfg.Board.ID})
}

// startState starts the state of the BMC.
func (b *BMC) startState() error {
	cfg := bmcstate.DefaultConfig()
	cfg.Parts = []string{partIdentity, partStore, partBus, partKeys, partNetwork, partHost, partHostTTY, partSensors, partLEDs}
	cfg.Quiesce = []func(context.Context) error{b.drainHost, b.stopPanel, b.closeHostConsole}
	cfg.Reset = func(bmcstate.Reason) {
		b.logger.Flush()
		if r, ok := b.cfg.Platform.(Restarter); ok {
			r.Restart()
		}
	}
	if b.states != nil {
		cfg.Changed = b.states.SetBMC
	}
	var err error
	b.bmc, err = bmcstate.New(cfg)
	return err
}

// canRestart is whether the platform can restart the BMC.
func (b *BMC) canRestart() bool {
	_, ok := b.cfg.Platform.(Restarter)
	return ok
}

func (b *BMC) restart(r bmcstate.Reason) error {
	if !b.canRestart() {
		return errNoRestart
	}
	return b.bmc.Restart(r)
}

// checkKeys makes sure that the keys in the store are fit for use.
func (b *BMC) checkKeys() error {
	if !b.cfg.WeakKeys {
		return nil
	}
	n, err := weakkeys.Remove(b.store)
	if err != nil {
		return fmt.Errorf("predictable keys of an earlier image cannot be deleted, the network stays off: %w", err)
	}
	if n > 0 {
		slog.Warn("keys of an earlier image were predictable and are deleted: the BMC gets new SSH and TLS keys", "count", n)
	}
	return nil
}

func (b *BMC) startNetwork(facts Facts) error {
	link, err := b.cfg.Network.Start(NetworkConfig{
		Hostname: b.settings.Hostname(), MAC: b.settings.MgmtMAC(), SharedMAC: facts.SharedMAC,
		Interface: b.settings.MgmtInterface(), Static: b.settings.MgmtIP(),
	})
	if err != nil {
		return err
	}
	b.link = link
	return nil
}

// newRedfish makes Redfish, the web UI and the accounts. Without a network
// there are only the accounts.
func (b *BMC) newRedfish(facts Facts) error {
	cfg := redfishunit.DefaultConfig()
	cfg.Cfg, cfg.Store, cfg.Kept = b.settings, b.store, b.kept
	cfg.Entropy = b.cfg.Platform.Entropy
	cfg.WebUI = facetui.Files()
	ports := b.cfg.Ports
	cfg.Port, cfg.Listen, cfg.NoRedirect = ports.HTTPS, ports.Listen, ports.NoRedirect
	cfg.Certs, cfg.Hosts, cfg.TLSLevel = ports.Certs, ports.Hosts, ports.TLSLevel
	cfg.Prompt = func(prompt string) (string, error) { return pwprompt.Read(b.tty, b.tty, prompt) }
	cfg.Say = func(line string) { _, _ = io.WriteString(b.tty, line+"\r\n") }
	if b.link != nil {
		p := b.describe(facts)
		cfg.Platform = &p
		cfg.WaitAddress = func(ctx context.Context) bool { return b.link.WaitReady(ctx).IsValid() }
	}
	var err error
	b.redfish, err = redfishunit.New(cfg)
	return err
}

// describe describes the BMC to Redfish.
func (b *BMC) describe(facts Facts) redfishbmc.Config {
	c := redfishbmc.DefaultConfig()
	c.Identity = redfishbmc.Identity{
		Manufacturer: cmp.Or(facts.Manufacturer, b.cfg.Board.Manufacturer), Model: cmp.Or(facts.Model, b.cfg.Board.Model),
		PartNumber: facts.PartNumber, SerialNumber: facts.SerialNumber, AssetTag: facts.AssetTag,
	}
	if facts.Unique != "" {
		c.Identity.UUID = redfishbmc.UUID(b.cfg.Board.ID, facts.Unique)
	}
	c.ChassisType = b.cfg.Board.Chassis
	c.Firmware = firmware()
	c.Host = b.cfg.Host.Lines != nil
	c.Network = netView{b.settings, b.link}
	c.Logs = b.logs
	c.States = b.web
	if b.restorer != nil {
		c.Restore = restoreSettings{b.settings}
	}
	if b.hostTTY != nil && !b.cfg.Ports.NoSSH {
		c.HostSSHPort = hostSSHPort
	}
	c.HTTPSPort = b.cfg.Ports.HTTPS
	c.Log = func(msg string, args ...any) {
		slog.Info(msg, append(args, slog.String(keys.Component, "redfish"))...)
	}
	if b.canRestart() {
		c.Restart = func(account string) { b.askRestart(b.web, account, "redfish") }
	}
	return c
}

// askRestart asks for a restart of the BMC over the bus, for a caller that
// expects no return. One that is refused is logged. A bus that does not answer
// must not keep the BMC from the restart that repairs it.
func (b *BMC) askRestart(v *busview.View, account, source string) {
	err := v.Restart(context.Background(), account, source)
	if err != nil && !busview.Refused(err) {
		slog.Warn("restarting the BMC without the internal bus", "err", err)
		err = b.restart(bmcstate.Reason{Text: "asked for by " + source, Actor: account})
	}
	if err != nil {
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
func (b *BMC) newOperator() (*operator.Operator, error) {
	svcs := []operator.Service{operator.Permanent(b.logger)}
	add := func(name string, run func(context.Context) error) {
		svcs = append(svcs, operator.PermanentFunc(name, run))
	}
	for _, p := range b.parts() {
		if p, ok := p.(Services); ok {
			svcs = append(svcs, p.Services()...)
		}
	}
	if t := b.cfg.Platform.Watchdog(); t != nil {
		// It is fed only while the supervisor loop goes round.
		var err error
		b.feeder, err = watchdog.New(watchdog.Config{Timer: t, Pulse: watchdog.PulseFunc(func() uint64 { return b.op.Ticks() })})
		if err != nil {
			return nil, err
		}
		svcs = append(svcs, operator.Permanent(b.feeder))
	}
	if b.host != nil {
		add("host", b.host.Run)
	}
	if b.panel != nil {
		add("panel", b.panel.Run)
	}
	if b.hostTTY != nil {
		svcs = append(svcs, b.hostTTY.services()...)
	}
	if b.restorer != nil {
		add("restore", b.restorer.Run)
		add("restore-bus", b.restoreView.Run)
	}
	if b.measure != nil && b.host != nil && len(b.sensors) > 0 {
		add("sensors-bus", b.measure.Run)
	}
	if b.indicators != nil {
		add("leds", b.indicators.Run)
		if b.leds != nil {
			add("leds-bus", b.leds.Run)
		}
	}
	for _, l := range b.loops {
		add(l.name, l.Run)
	}
	for i, m := range b.sensors {
		add(b.cfg.Control[i].Name, m.Run)
	}
	svcs = append(svcs, b.labServices()...)
	add("state", b.bmc.Run)
	if b.plane != nil {
		svcs = append(svcs, operator.Permanent(b.plane.Service()))
	}
	if b.states != nil {
		add("state-bus", b.states.Run)
	}
	if b.console != nil {
		add("console-bus", b.console.Run)
	}
	if b.web != nil {
		add("redfish-bus", b.web.Run)
	}
	local, err := b.newShell("")
	if err != nil {
		return nil, err
	}
	add("console", func(ctx context.Context) error { return runShell(ctx, local, b.tty) })
	if b.redfish.Eraser != nil {
		add("eraser", b.redfish.Eraser.Run)
	}
	if b.redfish.Service != nil {
		add("redfish", b.redfish.Service.Run)
	}
	if b.redfish.Redirect != nil {
		add("http-redirect", b.redfish.Redirect.Run)
	}
	if b.link != nil && !b.cfg.Ports.NoSSH && b.cfg.Platform.Entropy() == nil {
		add("ssh", b.runSSH)
		if b.hostTTY != nil {
			add("ssh-host", b.runHostSSH)
		}
	}

	cfg := operator.DefaultConfig()
	cfg.Name = "cairn"
	cfg.MemoryLimit = b.cfg.Platform.MemoryLimit()
	cfg.Supervise.Heartbeat = heartbeat
	cfg.Services = svcs
	return operator.New(cfg)
}

// parts are the parts of the board that may have services and commands.
func (b *BMC) parts() []any {
	ps := []any{b.cfg.Platform}
	if b.cfg.Store != nil {
		ps = append(ps, b.cfg.Store)
	}
	if b.link != nil {
		ps = append(ps, b.link)
	}
	if b.cfg.Host.Lines != nil {
		ps = append(ps, b.cfg.Host.Lines)
	}
	if b.cfg.Host.Console != nil {
		ps = append(ps, b.cfg.Host.Console)
	}
	if b.cfg.Indicators != nil {
		ps = append(ps, b.cfg.Indicators)
	}
	if b.cfg.Identity != nil {
		ps = append(ps, b.cfg.Identity)
	}
	return ps
}

// sessionUser is the account of an SSH session.
func sessionUser(rw io.ReadWriter) string {
	if s, ok := rw.(*sshd.Session); ok {
		return s.User
	}
	return "unknown"
}

// runSSH serves the console over SSH.
func (b *BMC) runSSH(ctx context.Context) error {
	return b.serveSSH(ctx, sshPort, func(rw io.ReadWriter) {
		// A shell per session, as it has the line and the history.
		sh, err := b.newShell(sessionUser(rw))
		if err != nil {
			slog.Error("ssh: no console", "err", err)
			return
		}
		sh.Run(rw)
	})
}
