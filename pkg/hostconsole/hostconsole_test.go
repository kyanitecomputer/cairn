// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package hostconsole_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/consolebus"
	"src.kyanite.computer/cairn/pkg/hostconsole"
)

// line is a line to a host.
type line struct {
	print func([]byte, bool)
	typed bytes.Buffer
	taken bool
	dead  error // of TakeInput(true)
	moves int
}

func (l *line) Write(b []byte) (int, error) { return l.typed.Write(b) }

func (l *line) TakeInput(take bool) error {
	l.moves++
	if take && l.dead != nil {
		return l.dead
	}
	l.taken = take
	return nil
}

func open(t *testing.T, cfg hostconsole.Config) (*hostconsole.Console, *line, *bytes.Buffer) {
	t.Helper()
	l, log := &line{}, &bytes.Buffer{}
	cfg.Open = func(received func([]byte, bool)) (hostconsole.Driver, error) {
		l.print = received
		return l, nil
	}
	cfg.Log = slog.New(slog.NewTextHandler(log, nil))
	c, err := hostconsole.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c, l, log
}

func attach(t *testing.T, c *hostconsole.Console, id, name string, types bool) consolebus.Session {
	t.Helper()
	s, err := c.Attach(id, consolebus.Who{Account: name, Source: "ssh"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if s.Types != types || s.ID == "" {
		t.Errorf("%s: %+v, want that it types: %v", name, s, types)
	}
	return s
}

func TestOutput(t *testing.T) {
	c, l, _ := open(t, hostconsole.Config{Keep: 30})
	if _, ok := c.Take(10); ok {
		t.Error("output before there is any")
	}
	expect := func(limit int, offset uint64, data string, losses int) {
		t.Helper()
		k, ok := c.Take(limit)
		if !ok || k.Offset != offset || string(k.Data) != data || k.Losses != losses {
			t.Errorf("Take = %d %q %d, want %d %q %d", k.Offset, k.Data, k.Losses, offset, data, losses)
		}
	}
	l.print([]byte("abcde"), false)
	<-c.Fresh()
	expect(3, 0, "abc", 0)
	expect(10, 3, "de", 0)
	l.print([]byte("fg"), true)
	l.print([]byte("h"), false)
	expect(100, 5, "fg[characters lost]h", 1)
	if _, ok := c.Take(10); ok {
		t.Error("the same output twice")
	}
	l.print([]byte(strings.Repeat("x", 20)+"0123456789abcdefghijklmnopqrst"), false)
	expect(100, 45, "0123456789abcdefghijklmnopqrst", 0)
	for limit, want := range map[int]string{3: "rst", 100: "0123456789abcdefghijklmnopqrst"} {
		if k := c.Last(limit); string(k.Data) != want || k.Offset != 75-uint64(len(want)) {
			t.Errorf("Last(%d) = %d %q, want %q", limit, k.Offset, k.Data, want)
		}
	}
}

func TestFirstOneTypes(t *testing.T) {
	c, l, log := open(t, hostconsole.Config{Sessions: 3})
	w, err := c.Attach("", consolebus.Who{Account: "watcher"}, true)
	if err != nil || w.Types || w.Writer != nil || l.taken {
		t.Errorf("a session that only watches: %+v, %v, input taken: %v", w, err, l.taken)
	}
	alice := attach(t, c, "", "alice", true)
	bob := attach(t, c, "", "bob", false)
	if bob.Writer == nil || bob.Writer.Account != "alice" || !l.taken {
		t.Errorf("bob sees %+v, input taken: %v", bob.Writer, l.taken)
	}
	if _, err := c.Attach("", consolebus.Who{Account: "carol"}, false); !errors.Is(err, consolebus.ErrFull) {
		t.Errorf("a fourth session: %v", err)
	}
	if err := errors.Join(c.Type(alice.ID, []byte("ls\r"))); err != nil {
		t.Error(err)
	}
	if err := c.Type(bob.ID, []byte("rm\r")); !errors.Is(err, consolebus.ErrNotWriter) {
		t.Errorf("bob types: %v", err)
	}
	if err := c.Detach(alice.ID); err != nil || l.taken {
		t.Errorf("Detach = %v, input taken: %v", err, l.taken)
	}
	if err := c.Type(alice.ID, nil); !errors.Is(err, consolebus.ErrNoSession) {
		t.Errorf("alice types after her session: %v", err)
	}
	attach(t, c, bob.ID, "bob", true)
	if got := l.typed.String(); got != "ls\r" || !l.taken {
		t.Errorf("the host got %q, input taken: %v", got, l.taken)
	}
	for _, want := range []string{"alice types", "alice no longer types", "bob types"} {
		if strings.Count(log.String(), want) != 1 {
			t.Errorf("no %q in the log: %s", want, log)
		}
	}
	if strings.Contains(log.String(), "ls") {
		t.Errorf("what is typed is in the log: %s", log)
	}
}

func TestLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, l, _ := open(t, hostconsole.Config{Lease: 30 * time.Second})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() { done <- c.Run(ctx) }()
		s := attach(t, c, "", "alice", true)
		for range 5 {
			time.Sleep(20 * time.Second)
			attach(t, c, s.ID, "alice", true)
		}
		time.Sleep(40 * time.Second)
		synctest.Wait()
		if l.taken {
			t.Error("a dead client keeps the input")
		}
		if _, err := c.Attach(s.ID, consolebus.Who{}, false); !errors.Is(err, consolebus.ErrNoSession) {
			t.Errorf("a session that ended: %v", err)
		}
		cancel()
		<-done
	})
}

func TestClose(t *testing.T) {
	c, l, _ := open(t, hostconsole.Config{})
	attach(t, c, "", "alice", true)
	if err := c.Close(t.Context()); err != nil || l.taken {
		t.Errorf("Close = %v, input taken: %v", err, l.taken)
	}
	if _, err := c.Attach("", consolebus.Who{Account: "bob"}, false); !errors.Is(err, consolebus.ErrClosed) {
		t.Errorf("a session while the BMC restarts: %v", err)
	}
}

func TestInputNotTaken(t *testing.T) {
	c, l, _ := open(t, hostconsole.Config{Sessions: 1})
	l.dead = errors.New("the register does not change")
	for range 2 {
		if _, err := c.Attach("", consolebus.Who{Account: "alice"}, false); !errors.Is(err, l.dead) {
			t.Errorf("Attach = %v", err)
		}
	}
	l.dead = nil
	attach(t, c, "", "alice", true)
}

func TestConfig(t *testing.T) {
	if _, err := hostconsole.New(hostconsole.Config{}); !errors.Is(err, hostconsole.ErrConfig) {
		t.Errorf("New = %v", err)
	}
	broken := errors.New("no such UART")
	_, err := hostconsole.New(hostconsole.Config{Open: func(func([]byte, bool)) (hostconsole.Driver, error) { return nil, broken }})
	if !errors.Is(err, broken) {
		t.Errorf("New = %v", err)
	}
	c, _, _ := open(t, hostconsole.Config{})
	if _, err := c.Attach("", consolebus.Who{}, false); err == nil {
		t.Error("a session of nobody")
	}
}
