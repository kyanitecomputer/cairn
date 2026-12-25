// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc_test

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soypat/lneto/x/netdev"

	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/core/netstack"
)

// wire is one end of a cable between two network stacks.
type wire struct {
	mac  [6]byte
	peer *wire

	mu    sync.Mutex
	queue [][]byte
}

var _ netdev.DevEthernet = (*wire)(nil)

func (w *wire) HardwareAddr6() ([6]byte, error)   { return w.mac, nil }
func (w *wire) SetEthRecvHandler(func([]byte))    {}
func (w *wire) MaxFrameSizeAndOffset() (int, int) { return 1518, 0 }

func (w *wire) SendOffsetEthFrame(frame []byte) error {
	w.peer.mu.Lock()
	defer w.peer.mu.Unlock()
	w.peer.queue = append(w.peer.queue, append([]byte(nil), frame...))
	return nil
}

func (w *wire) EthPoll(buf []byte) (off, n int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.queue) == 0 {
		return 0, 0, nil
	}
	n = copy(buf, w.queue[0])
	w.queue = w.queue[1:]
	return 0, n, nil
}

// bmcAndClient returns two running network stacks, the first of them that of
// the BMC at 10.0.0.1.
func bmcAndClient(t *testing.T) (bmc, client *netstack.Stack) {
	t.Helper()
	a, b := &wire{mac: [6]byte{2, 0, 0, 0, 0, 1}}, &wire{mac: [6]byte{2, 0, 0, 0, 0, 2}}
	a.peer, b.peer = b, a
	start := func(w *wire, addr string, peer [6]byte) *netstack.Stack {
		s, err := netstack.New(netstack.Config{MAC: w.mac, StaticAddr: netip.MustParseAddr(addr)})
		if err != nil {
			t.Fatal(err)
		}
		s.Netstack().StackAsync().SetGatewayHardwareAddr(peer)
		ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
		done := make(chan struct{})
		go func() {
			_ = s.Run(ctx, w)
			close(done)
		}()
		t.Cleanup(func() {
			cancel()
			<-done
		})
		return s
	}
	return start(a, "10.0.0.1", b.mac), start(b, "10.0.0.2", a.mac)
}

// TestTurnOffOnNetstack: on the network stack of the BMC, what the service still
// offers is there at once after a reset, whatever clients were connected, and
// turning all of it off does not wait for them.
func TestTurnOffOnNetstack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bmc, client := bmcAndClient(t)
		var enabled atomic.Bool
		enabled.Store(true)
		var writing atomic.Int32
		r := newSvcRig(t, func(c *redfishbmc.ServiceConfig, r *svcRig) {
			c.Enabled = enabled.Load
			c.Listen = func(port int) (net.Listener, error) {
				r.listens = append(r.listens, port)
				l, err := bmc.Socket(t.Context(), "tcp", syscall.AF_INET, syscall.SOCK_STREAM, &net.TCPAddr{Port: port}, nil)
				if err != nil {
					return nil, err
				}
				return l.(net.Listener), nil
			}
			c.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/big" {
					writing.Add(1)
					defer writing.Add(-1)
					_, _ = w.Write(make([]byte, 1<<20))
				}
			})
		})
		r.addAdmin(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := r.run(ctx)
		defer func() {
			cancel()
			<-done
		}()
		time.Sleep(time.Second)

		// request sends a request and reads the first bytes of the answer.
		request := func(path string) net.Conn {
			t.Helper()
			c, err := client.Socket(t.Context(), "tcp", syscall.AF_INET, syscall.SOCK_STREAM, nil, &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 443})
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			conn := tls.Client(c.(net.Conn), &tls.Config{RootCAs: r.roots, ServerName: "bmc", Time: func() time.Time { return certsFrom.Add(24 * time.Hour) }})
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			if _, err := io.WriteString(conn, "GET "+path+" HTTP/1.1\r\nHost: bmc\r\n\r\n"); err != nil {
				t.Fatalf("GET %s: %v", path, err)
			}
			if _, err := io.ReadFull(conn, make([]byte, 12)); err != nil {
				t.Fatalf("GET %s: %v", path, err)
			}
			return conn
		}
		request("/idle")
		request("/big") // and reads no further
		time.Sleep(3 * time.Second)
		if writing.Load() != 1 {
			t.Fatal("the download is not stuck")
		}

		r.svc.Reset()
		start := time.Now()
		request("/after")
		if d := time.Since(start); d > time.Second {
			t.Errorf("the service was away for %v after a reset", d)
		}
		if writing.Load() != 0 {
			t.Error("a request outlived the reset")
		}
		if len(r.listens) != 1 {
			t.Errorf("%d listeners", len(r.listens))
		}

		request("/big")
		time.Sleep(3 * time.Second)
		enabled.Store(false)
		start = time.Now()
		r.svc.Notify()
		for r.state() != redfishbmc.StateDisabled && time.Since(start) < time.Minute {
			time.Sleep(10 * time.Millisecond)
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("turning it off took %v", d)
		}
	})
}
