// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/bmcstate"
	"src.kyanite.computer/cairn/pkg/hostpower"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/operator"
	"src.kyanite.computer/core/watchdog"
)

var errBroken = errors.New("broken on purpose")

// tty is a serial console with somebody at it.
type tty struct {
	in io.Reader

	mu  sync.Mutex
	out strings.Builder
}

func (t *tty) Read(b []byte) (int, error) { return t.in.Read(b) }

func (t *tty) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.out.Write(b)
}

func (t *tty) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.out.String()
}

// platform is a chip that is not there.
type platform struct {
	*tty
	keys    io.Writer // what is typed
	entropy error
	dog     watchdog.Timer
	failed  chan error
}

func newPlatform() *platform {
	r, w := io.Pipe()
	return &platform{tty: &tty{in: r}, keys: w, failed: make(chan error, 1)}
}

func (*platform) Name() string               { return "fake chip" }
func (p *platform) Console() io.ReadWriter   { return p.tty }
func (p *platform) Entropy() error           { return p.entropy }
func (p *platform) Watchdog() watchdog.Timer { return p.dog }
func (*platform) MemoryLimit() int64         { return 0 }
func (p *platform) Fail(err error)           { p.failed <- err }

// restartable is a chip that can restart the BMC.
type restartable struct {
	*platform
	restarted chan struct{}
}

func (p restartable) Restart() { p.restarted <- struct{}{} }

type dog struct{ kicks chan struct{} }

func (d dog) Timeout() time.Duration { return 6 * time.Second }

func (d dog) Kick() {
	select {
	case d.kicks <- struct{}{}:
	default:
	}
}

type store struct {
	kv  *cfgstore.Store
	err error
}

func (s store) Open() (*cfgstore.Store, error) { return s.kv, s.err }

type network struct {
	err error
	got NetworkConfig
}

func (n *network) Start(c NetworkConfig) (Link, error) {
	n.got = c
	if n.err != nil {
		return nil, n.err
	}
	return link{}, nil
}

// link never gets an address, so that no test opens a port.
type link struct{}

func (link) Interfaces() []redfishbmc.Interface { return []redfishbmc.Interface{{ID: "eth0"}} }

func (link) WaitReady(ctx context.Context) netip.Addr {
	<-ctx.Done()
	return netip.Addr{}
}

func (link) Services() []operator.Service {
	return []operator.Service{operator.PermanentFunc("frames", func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})}
}

// host is on, and nobody can change that.
type host struct{}

func (h host) Open() (hostpower.Driver, error) { return h, nil }
func (host) PowerGood() (bool, error)          { return true, nil }
func (host) Buttons() []bmcdev.Button          { return nil }
func (host) Press(bmcdev.Button) error         { return errBroken }
func (host) Release(bmcdev.Button) error       { return nil }

func ramStore(t *testing.T) *cfgstore.Store {
	t.Helper()
	kv, err := cfgstore.OpenRAMPage(ramStoreSize, cfgstore.MaxRAMPageSize)
	if err != nil {
		t.Fatal(err)
	}
	return kv
}

func board(p Platform) Config {
	return Config{Board: Board{ID: "test-board", Manufacturer: "Example", Model: "One"}, Platform: p}
}

// start opens the parts of cfg and runs the services until the test ends.
func start(t *testing.T, cfg Config) *BMC {
	t.Helper()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		if c, ok := cfg.Platform.Console().(*tty).in.(io.Closer); ok {
			_ = c.Close() // the console waits for a key, whatever the context says
		}
		<-done
	})
	return s
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 1000 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("never: %s", what)
}

// typeUntil types a command again and again until the console shows want: right
// after the start the bus has not told the console anything yet.
func (p *platform) typeUntil(t *testing.T, command, want string) {
	t.Helper()
	for range 100 {
		_, _ = io.WriteString(p.keys, command+"\r")
		for range 10 {
			if strings.Contains(p.String(), want) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	t.Fatalf("%s never shows %q:\n%s", command, want, p)
}

func services(s *BMC) []string {
	var names []string
	for _, c := range s.op.Tree().Children {
		names = append(names, c.Name)
	}
	return names
}

func TestLeftOutIsNotThere(t *testing.T) {
	p := newPlatform()
	s := start(t, board(p))
	for _, name := range services(s) {
		if slices.Contains([]string{"redfish", "ssh", "http-redirect", "watchdog", "eraser"}, name) {
			t.Errorf("service %s of a board without the part", name)
		}
	}
	if st := s.bmc.Status(); st.State != bmcstate.Ready {
		t.Errorf("a board without parts is %v: %v", st.State, st.Problems)
	}
	_, _ = io.WriteString(p.keys, "power status\rreboot\r")
	p.typeUntil(t, "show state", "BMC:         ready")
	if !strings.Contains(p.String(), `unknown command: "reboot"`) {
		t.Errorf("a reboot command without a way to restart:\n%s", p)
	}
	if out := p.String(); strings.Contains(out, "host power") {
		t.Errorf("a power command without a host:\n%s", out)
	}
}

func TestEverythingThere(t *testing.T) {
	p := restartable{newPlatform(), make(chan struct{}, 1)}
	p.dog = dog{make(chan struct{}, 1)}
	n := &network{}
	cfg := board(p)
	cfg.Store, cfg.Network, cfg.Host = store{kv: ramStore(t)}, n, Host{Lines: host{}}
	cfg.Defaults.Hostname, cfg.Defaults.MgmtMAC = "bmc7", [6]byte{2, 0, 0, 0, 0, 7}
	s := start(t, cfg)

	for _, want := range []string{"frames", "watchdog", "state", "state-bus", "console", "console-bus", "redfish-bus", "host", "redfish", "ssh", "eraser"} {
		if !slices.Contains(services(s), want) {
			t.Errorf("no service %s in %v", want, services(s))
		}
	}
	if n.got.Hostname != "bmc7" || n.got.MAC != cfg.Defaults.MgmtMAC {
		t.Errorf("the network got %+v", n.got)
	}
	<-p.dog.(dog).kicks
	p.typeUntil(t, "power status", "host power: on for")
	p.typeUntil(t, "power reset", "cannot do that to its host")
	_, _ = io.WriteString(p.keys, "reboot\r")
	<-p.restarted
	if st := s.bmc.Status(); st.State != bmcstate.Restarting {
		t.Errorf("state on the way down: %v", st.State)
	}
}

type unit struct {
	facts Facts
	err   error
}

func (u unit) Read() (Facts, error) { return u.facts, u.err }

func TestIdentity(t *testing.T) {
	n := &network{}
	cfg := board(newPlatform())
	cfg.Network = n
	facts := Facts{MAC: [6]byte{2, 1, 1, 1, 1, 1}, SerialNumber: "S1", Unique: "one"}
	// What could be read counts, although the rest could not.
	cfg.Identity = unit{facts, errBroken}
	b := start(t, cfg)
	if n.got.MAC != facts.MAC {
		t.Errorf("the network got the address %x", n.got.MAC)
	}
	if ps := b.bmc.Status().Problems; len(ps) != 1 || ps[0].Part != partIdentity {
		t.Errorf("problems = %v", ps)
	}
	got := b.describe(facts).Identity
	facts.Unique = "two"
	other := b.describe(facts).Identity
	if got.SerialNumber != "S1" || got.UUID == "" || got.UUID == other.UUID {
		t.Errorf("identities %+v and %+v", got, other)
	}
}

// full is a chip with everything that is optional.
type full struct {
	restartable
	mac [6]byte
	did []string
}

func (f *full) Start()               { f.did = append(f.did, "start") }
func (f *full) Report(io.Writer)     { f.did = append(f.did, "report") }
func (f *full) MAC() ([6]byte, bool) { return f.mac, f.mac != [6]byte{} }
func (*full) Boot() string           { return "#3, reset by a test" }
func (*full) CPUIdle() time.Duration { return time.Second }

func TestWhatTheChipTells(t *testing.T) {
	p := &full{restartable: restartable{platform: newPlatform()}, mac: [6]byte{2, 9, 9, 9, 9, 9}}
	p.dog = dog{make(chan struct{}, 1)}
	n := &network{}
	cfg := board(p)
	cfg.Network = n
	b := start(t, cfg)
	if !slices.Equal(p.did, []string{"start", "report"}) {
		t.Errorf("the chip did %v", p.did)
	}
	if n.got.MAC != p.mac {
		t.Errorf("the network got the address %x", n.got.MAC)
	}
	if f, err := b.identify(); err != nil || f.Unique != "020909090909" {
		t.Errorf("facts %+v, %v", f, err)
	}
	_, _ = io.WriteString(p.keys, "show system\rwdt\r")
	for _, want := range []string{"#3, reset by a test", "watchdog: 6s"} {
		eventually(t, want, func() bool { return strings.Contains(p.String(), want) })
	}
}

func TestBrokenPartsAreSaid(t *testing.T) {
	p := newPlatform()
	cfg := board(p)
	cfg.Store, cfg.Network = store{err: errBroken}, &network{err: errBroken}
	s := start(t, cfg)

	st := s.bmc.Status()
	var parts []string
	for _, pr := range st.Problems {
		parts = append(parts, pr.Part)
	}
	slices.Sort(parts)
	if st.State != bmcstate.Degraded || !slices.Equal(parts, []string{partNetwork, partStore}) {
		t.Errorf("state %v with problems in %v", st.State, parts)
	}
	p.typeUntil(t, "show state", "network    warning: broken on purpose")
	if slices.Contains(services(s), "ssh") || slices.Contains(services(s), "redfish") {
		t.Errorf("services of a network that did not start: %v", services(s))
	}
}

// TestNoKeysNoNetwork has the two reasons why keys cannot be used.
func TestNoKeysNoNetwork(t *testing.T) {
	p := newPlatform()
	p.entropy = errBroken
	cfg := board(p)
	cfg.Network = &network{}
	s := start(t, cfg)
	if slices.Contains(services(s), "ssh") {
		t.Error("ssh without random numbers")
	}
	if ps := s.bmc.Status().Problems; len(ps) != 1 || ps[0].Part != partKeys {
		t.Errorf("problems without random numbers: %v", ps)
	}

	kv := ramStore(t)
	if err := kv.Set("ssh.host_key_ed25519", []byte("predictable")); err != nil {
		t.Fatal(err)
	}
	cfg = board(newPlatform())
	cfg.Store, cfg.WeakKeys = store{kv: kv}, true
	start(t, cfg)
	if _, err := kv.Get("ssh.host_key_ed25519"); !errors.Is(err, cfgstore.ErrNotFound) {
		t.Errorf("the predictable key is still there: %v", err)
	}
}

// TestAccountsOnlyOnTheSerialConsole looks at the shell of an SSH session.
func TestAccountsOnlyOnTheSerialConsole(t *testing.T) {
	cfg := board(newPlatform())
	cfg.Network = &network{}
	s := start(t, cfg)
	for user, want := range map[string]bool{"": true, "alice": false} {
		sh, err := s.newShell(user)
		if err != nil {
			t.Fatal(err)
		}
		session := &tty{in: strings.NewReader("user list\r")}
		sh.Run(session)
		if got := !strings.Contains(session.String(), "unknown command"); got != want {
			t.Errorf("user %q: user command there = %v\n%s", user, got, session)
		}
	}
}

func TestFail(t *testing.T) {
	p := newPlatform()
	cfg := board(p)
	cfg.Host.Lines = crasher{}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	go s.Run(context.Background())
	t.Cleanup(func() { _ = p.in.(io.Closer).Close() })
	select {
	case err := <-p.failed:
		if err == nil {
			t.Error("failed without a reason")
		}
	case <-time.After(time.Minute):
		t.Fatal("the platform was not told")
	}
}

// crasher is a host whose driver cannot go on.
type crasher struct{ host }

func (crasher) Services() []operator.Service {
	return []operator.Service{operator.PermanentFunc("crasher", func(context.Context) error { return errBroken })}
}

func TestNormalize(t *testing.T) {
	good := board(newPlatform())
	for name, edit := range map[string]func(*Config){
		"no platform":     func(c *Config) { c.Platform = nil },
		"no model":        func(c *Config) { c.Board.Model = "" },
		"no manufacturer": func(c *Config) { c.Board.Manufacturer = "" },
		"no ID":           func(c *Config) { c.Board.ID = "" },
		"dot in the ID":   func(c *Config) { c.Board.ID = "a.b" },
	} {
		c := good
		edit(&c)
		if err := c.Normalize(); !errors.Is(err, ErrConfig) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := good.Normalize(); err != nil || good.Board.Chassis == "" || good.Defaults.Hostname == "" {
		t.Errorf("good config: %v, %+v", err, good)
	}
}

// Without a terminal the input of the console ends at once. That must not use up
// the restarts of the supervisor.
func TestConsoleWithoutInput(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	tty := struct {
		io.Reader
		io.Writer
	}{strings.NewReader(""), io.Discard}
	go func() { done <- runShell(ctx, console.New(console.Config{}), tty) }()
	select {
	case err := <-done:
		t.Fatalf("the console service ended: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	<-done
}
