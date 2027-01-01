// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"

	"src.kyanite.computer/cairn/pkg/bmcstate"
	"src.kyanite.computer/cairn/pkg/consolebus"
	"src.kyanite.computer/cairn/pkg/hostconsole"
	"src.kyanite.computer/cairn/pkg/hostssh"
)

// com is a host that answers every key with itself.
type com struct {
	broken error
	print  func([]byte, bool)

	mu    sync.Mutex
	taken bool
}

func (c *com) Open(received func([]byte, bool)) (hostconsole.Driver, error) {
	c.print = received
	return c, c.broken
}

func (c *com) Write(b []byte) (int, error) { c.print(b, false); return len(b), nil }

func (c *com) TakeInput(take bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.taken = take
	return nil
}

func (c *com) isTaken() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.taken
}

// TestHostConsole goes from a terminal over the bus to the host and back.
func TestHostConsole(t *testing.T) {
	p := restartable{newPlatform(), make(chan struct{}, 1)}
	h := &com{}
	cfg := board(p)
	cfg.Network, cfg.Host = &network{}, Host{Lines: host{}, Console: h}
	b := start(t, cfg)
	if s := services(b); !slices.Contains(s, "ssh-host") || !slices.Contains(s, "hostconsole-bus") {
		t.Errorf("services %v", s)
	}
	h.print([]byte("\x1b[1mbooted\x1b[0m\r\n"), false)
	p.typeUntil(t, "show hostlog", "booted\r\n")
	if strings.Contains(p.String(), "\x1b[1mbooted") {
		t.Error("the host talks to the terminal of the BMC")
	}

	r, w := io.Pipe()
	term := &tty{in: r}
	done := make(chan error, 1)
	go func() {
		done <- hostssh.Run(t.Context(), b.hostTTY.client, consolebus.Who{Account: "alice", Source: "ssh"}, term)
	}()
	eventually(t, "a session", func() bool { return strings.Contains(term.String(), "you type") })
	if !h.isTaken() {
		t.Error("somebody types, and the connector has the input")
	}
	_, _ = io.WriteString(w, "secret word\r")
	eventually(t, "the echo", func() bool { return strings.Contains(term.String(), "secret word") })
	for _, e := range b.logs.Entries() {
		if strings.Contains(e.Message, "secret word") || strings.Contains(e.Message, "booted") {
			t.Errorf("the console of the host is in the log: %q", e.Message)
		}
	}

	_, _ = io.WriteString(p.keys, "reboot\r")
	<-p.restarted
	if h.isTaken() {
		t.Error("the BMC restarts, and the connector has no input")
	}
	_ = w.Close()
	<-done
}

func TestBrokenHostConsole(t *testing.T) {
	cfg := board(newPlatform())
	cfg.Host = Host{Lines: host{}, Console: &com{broken: errBroken}}
	b := start(t, cfg)
	if b.hostTTY != nil || !slices.ContainsFunc(b.bmc.Status().Problems, func(p bmcstate.Problem) bool { return p.Part == partHostTTY }) {
		t.Errorf("problems %v", b.bmc.Status().Problems)
	}
	if _, err := b.cfg.Host.Console.Open(nil); !errors.Is(err, errBroken) {
		t.Error(err)
	}
}
