// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package hostssh_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/consolebus"
	"src.kyanite.computer/cairn/pkg/hostconsole"
	"src.kyanite.computer/cairn/pkg/hostssh"
)

// line is a console of a host without the bus in between.
type line struct {
	*hostconsole.Console
	print func([]byte, bool)
	typed bytes.Buffer
	take  []func(consolebus.Chunk)
}

func (l *line) Write(b []byte) (int, error) { return l.typed.Write(b) }
func (*line) TakeInput(bool) error          { return nil }

func (l *line) Follow(take func(consolebus.Chunk)) (func(), error) {
	l.take = append(l.take, take)
	return func() {}, nil
}

func (l *line) Last(_ context.Context, limit uint32) (consolebus.Chunk, error) {
	return l.Console.Last(int(limit)), nil
}

func (l *line) Attach(_ context.Context, id string, who consolebus.Who, watches bool) (consolebus.Session, error) {
	return l.Console.Attach(id, who, watches)
}

func (l *line) Detach(_ context.Context, id string) error { return l.Console.Detach(id) }

func (l *line) Type(_ context.Context, id string, data []byte) error { return l.Console.Type(id, data) }

// say makes the host print something, and everybody see it.
func (l *line) say(text string, lost bool) {
	l.print([]byte(text), lost)
	for {
		c, ok := l.Take(1000)
		if !ok {
			break
		}
		for _, take := range l.take {
			take(c)
		}
	}
	synctest.Wait()
}

func newLine(t *testing.T) *line {
	t.Helper()
	l := &line{}
	var err error
	l.Console, err = hostconsole.New(hostconsole.Config{Open: func(received func([]byte, bool)) (hostconsole.Driver, error) {
		l.print = received
		return l, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// terminal is somebody at a terminal.
type terminal struct {
	io.Reader
	bytes.Buffer
	keys *io.PipeWriter
	done chan error
}

func (t *terminal) Read(b []byte) (int, error) { return t.Reader.Read(b) }

func (t *terminal) typeKeys(s string) {
	_, _ = io.WriteString(t.keys, s)
	synctest.Wait()
}

// shown returns what came since the last call.
func (t *terminal) shown() string {
	synctest.Wait()
	defer t.Reset()
	return t.String()
}

func login(t *testing.T, l *line, name string) *terminal {
	r, w := io.Pipe()
	tt := &terminal{Reader: r, keys: w, done: make(chan error, 1)}
	go func() {
		tt.done <- hostssh.Run(t.Context(), l, consolebus.Who{Account: name, Source: "ssh"}, tt)
	}()
	synctest.Wait()
	return tt
}

func TestSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLine(t)
		l.say("booted\r\nlogin: ", false)
		alice := login(t, l, "alice")
		if out := alice.shown(); !strings.HasPrefix(out, "booted\r\nlogin: ") || !strings.Contains(out, "you type") {
			t.Errorf("alice sees %q", out)
		}
		bob := login(t, l, "bob")
		if out := bob.shown(); !strings.Contains(out, "alice types on the console of the host (ssh), you watch") {
			t.Errorf("bob sees %q", out)
		}
		alice.typeKeys("root\r")
		bob.typeKeys("rm\r")
		if got := l.typed.String(); got != "root\r" {
			t.Errorf("the host got %q", got)
		}
		if out := bob.shown(); out != "\a" {
			t.Errorf("bob sees %q when he types", out)
		}
		l.say("# ", false)
		l.say("x", true)
		for _, who := range []*terminal{alice, bob} {
			if out := who.shown(); out != "# x[characters lost]" {
				t.Errorf("the terminal shows %q", out)
			}
		}

		// Both stay for longer than a session without them would.
		time.Sleep(5 * time.Minute)
		if out := alice.shown() + bob.shown(); out != "" {
			t.Errorf("the terminals show %q", out)
		}
		_ = alice.keys.Close()
		if err := <-alice.done; err != nil {
			t.Errorf("alice left: %v", err)
		}
		// Her last key must not be the first of his.
		bob.typeKeys("y")
		if got := l.typed.String(); got != "root\r" {
			t.Errorf("the host got %q", got)
		}
		if out := bob.shown(); !strings.Contains(out, "you type") {
			t.Errorf("bob sees %q after alice left", out)
		}
		bob.typeKeys("ls\r")
		if got := l.typed.String(); got != "root\rls\r" {
			t.Errorf("the host got %q", got)
		}
		_ = l.Close(t.Context()) // the BMC restarts
		bob.typeKeys("x")
		if err := <-bob.done; !errors.Is(err, consolebus.ErrClosed) {
			t.Errorf("bob: %v", err)
		}
		if out := bob.shown(); !strings.Contains(out, "the session ends: "+consolebus.ErrClosed.Error()) {
			t.Errorf("bob sees %q at the end", out)
		}
		_ = bob.keys.Close()
	})
}

func TestStartsWithALine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLine(t)
		l.say(strings.Repeat("0123456789abcd\r\n", 2000)+"login: ", false)
		tt := login(t, l, "alice")
		out := tt.shown()
		if !strings.HasPrefix(out, "0123456789abcd\r\n") || !strings.Contains(out, "login: ") || len(out) < 16000 || len(out) > 17000 {
			t.Errorf("%d bytes that start with %.40q", len(out), out)
		}
		// A chunk that the terminal has in part, one that it has, and one after a gap.
		end := l.Console.Last(0).Offset
		for _, c := range []consolebus.Chunk{{Offset: end - 7, Data: []byte("login: root")}, {Offset: end - 7, Data: []byte("login: ")}, {Offset: end + 10, Data: []byte("!")}} {
			l.take[0](c)
		}
		if out := tt.shown(); out != "root[characters lost]!" {
			t.Errorf("the terminal shows %q", out)
		}
		_ = tt.keys.Close()
		<-tt.done
	})
}

// refusing refuses all sessions.
type refusing struct{ *line }

func (refusing) Attach(context.Context, string, consolebus.Who, bool) (consolebus.Session, error) {
	return consolebus.Session{}, consolebus.ErrFull
}

func TestRefused(t *testing.T) {
	var out struct {
		io.Reader
		bytes.Buffer
	}
	out.Reader = strings.NewReader("")
	err := hostssh.Run(t.Context(), refusing{newLine(t)}, consolebus.Who{Account: "alice"}, struct {
		io.Reader
		io.Writer
	}{out.Reader, &out.Buffer})
	if !errors.Is(err, consolebus.ErrFull) || !strings.Contains(out.String(), consolebus.ErrFull.Error()) {
		t.Errorf("Run = %v, the terminal shows %q", err, out.String())
	}
}
