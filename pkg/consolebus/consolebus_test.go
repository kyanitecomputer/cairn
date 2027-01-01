// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package consolebus_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"src.kyanite.computer/cairn/pkg/consolebus"
	"src.kyanite.computer/cairn/pkg/hostconsole"
	"src.kyanite.computer/core/auth"
	"src.kyanite.computer/core/mgmt"
)

const device = "bmc1"

// host is the other end of the line.
type host struct {
	print func([]byte, bool)

	mu    sync.Mutex
	typed bytes.Buffer
}

func (h *host) Write(b []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.typed.Write(b)
}

func (h *host) got() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.typed.String()
}

func (*host) TakeInput(bool) error { return nil }

// serve puts a console on a bus and returns what connects to it.
func serve(t *testing.T) (h *host, connect func(rights ...auth.Capability) *consolebus.Client) {
	t.Helper()
	pb := auth.NewPolicy().DenySystem()
	consolebus.Allow(pb, "client")
	policy, err := pb.Build()
	if err != nil {
		t.Fatal(err)
	}
	plane, err := mgmt.Start(mgmt.Config{Domain: "local", Device: device, Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	h = &host{}
	owner, err := hostconsole.New(hostconsole.Config{Open: func(received func([]byte, bool)) (hostconsole.Driver, error) {
		h.print = received
		return h, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := plane.ConnectLocal("owner", consolebus.CapServe)
	if err != nil {
		t.Fatal(err)
	}
	server, err := consolebus.NewServer(consolebus.ServerConfig{Conn: conn, Device: device, Owner: owner})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = server.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; conn.Close(); plane.Server().Shutdown() })
	return h, func(rights ...auth.Capability) *consolebus.Client {
		conn, err := plane.ConnectLocal("client", rights...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		c, err := consolebus.NewClient(consolebus.ClientConfig{Conn: conn, Device: device})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
}

// answers waits until the server runs.
func answers(t *testing.T, c *consolebus.Client) {
	t.Helper()
	for range 500 {
		if _, err := c.Last(t.Context(), 1); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the server does not answer")
}

func TestOutput(t *testing.T) {
	h, connect := serve(t)
	c := connect(consolebus.CapWatch)
	answers(t, c)
	chunks := make(chan consolebus.Chunk, 100)
	stop, err := c.Follow(func(k consolebus.Chunk) { chunks <- k })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Last(t.Context(), 1); err != nil { // the subscription is there then
		t.Fatal(err)
	}
	h.print([]byte("hello "), false)
	if k := <-chunks; k.Offset != 0 || string(k.Data) != "hello " || k.Losses != 0 {
		t.Errorf("got %+v", k)
	}
	h.print([]byte("world"), true)
	if k := <-chunks; k.Offset != 6 || string(k.Data) != "world"+consolebus.LostText || k.Losses != 1 {
		t.Errorf("got %+v", k)
	}
	stop()
	all := "hello world" + consolebus.LostText
	for limit, want := range map[uint32]string{0: all, 5: "lost]"} {
		if k, err := c.Last(t.Context(), limit); err != nil || string(k.Data) != want || k.Offset != uint64(len(all)-len(want)) {
			t.Errorf("Last(%d) = %+v, %v", limit, k, err)
		}
	}
	// All that is kept fits into one message.
	h.print([]byte(strings.Repeat("x", 300<<10)), false)
	if k, err := c.Last(t.Context(), 0); err != nil || len(k.Data) < 200<<10 {
		t.Errorf("Last of a full console: %d bytes, %v", len(k.Data), err)
	}
}

func TestSessions(t *testing.T) {
	h, connect := serve(t)
	c := connect(consolebus.CapWatch, consolebus.CapType)
	answers(t, c)
	ctx := t.Context()
	alice, err := c.Attach(ctx, "", consolebus.Who{Account: "alice", Source: "ssh"}, false)
	if err != nil || !alice.Types || alice.Lease < time.Second {
		t.Fatalf("alice: %+v, %v", alice, err)
	}
	bob, err := c.Attach(ctx, "", consolebus.Who{Account: "bob", Source: "ssh"}, false)
	if err != nil || bob.Types || bob.Writer == nil || *bob.Writer != (consolebus.Who{Account: "alice", Source: "ssh"}) {
		t.Fatalf("bob: %+v, %v", bob, err)
	}
	long := strings.Repeat("0123456789", 1000)
	if err := c.Type(ctx, alice.ID, []byte(long)); err != nil || h.got() != long {
		t.Errorf("Type = %v, the host got %d bytes", err, len(h.got()))
	}
	if err := c.Type(ctx, bob.ID, []byte("x")); !errors.Is(err, consolebus.ErrNotWriter) {
		t.Errorf("bob types: %v", err)
	}
	if err := c.Detach(ctx, alice.ID); err != nil {
		t.Error(err)
	}
	if err := c.Detach(ctx, alice.ID); !errors.Is(err, consolebus.ErrNoSession) {
		t.Errorf("a second Detach: %v", err)
	}
	if bob, err = c.Attach(ctx, bob.ID, consolebus.Who{}, false); err != nil || !bob.Types {
		t.Errorf("bob after alice: %+v, %v", bob, err)
	}
}

func TestWatchingIsNotTyping(t *testing.T) {
	_, connect := serve(t)
	c := connect(consolebus.CapWatch)
	answers(t, c)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := c.Attach(ctx, "", consolebus.Who{Account: "eve"}, false); err == nil {
		t.Error("a client without the right opened a session")
	}
}

func TestConfig(t *testing.T) {
	if _, err := consolebus.NewServer(consolebus.ServerConfig{}); !errors.Is(err, consolebus.ErrConfig) {
		t.Errorf("NewServer = %v", err)
	}
	if _, err := consolebus.NewClient(consolebus.ClientConfig{}); !errors.Is(err, consolebus.ErrConfig) {
		t.Errorf("NewClient = %v", err)
	}
}
