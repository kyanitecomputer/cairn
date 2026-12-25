// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	stdnet "net"
	"net/http"
	"net/netip"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
	"src.kyanite.computer/core/netstack"
	"src.kyanite.computer/core/passhash"
	"src.kyanite.computer/core/pqtls"
	"src.kyanite.computer/redfish/auth"
)

// wireEnd is one of the two network devices on a cable. As Linux does, it drops
// TCP that arrives in a broadcast frame.
type wireEnd struct {
	mac [6]byte
	out *wireEnd

	mu     sync.Mutex
	frames [][]byte
}

func (w *wireEnd) HardwareAddr6() ([6]byte, error)   { return w.mac, nil }
func (w *wireEnd) MaxFrameSizeAndOffset() (int, int) { return 1518, 0 }
func (w *wireEnd) SetEthRecvHandler(func([]byte))    {}

func (w *wireEnd) SendOffsetEthFrame(frame []byte) error {
	const typeIPv4, protoTCP = 0x08, 6
	if frame[12] == typeIPv4 && frame[13] == 0 && frame[23] == protoTCP && bytes.Equal(frame[:6], bytes.Repeat([]byte{0xff}, 6)) {
		return nil
	}
	w.out.mu.Lock()
	defer w.out.mu.Unlock()
	w.out.frames = append(w.out.frames, bytes.Clone(frame))
	return nil
}

func (w *wireEnd) EthPoll(buf []byte) (off, n int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.frames) == 0 {
		return 0, 0, nil
	}
	n = copy(buf, w.frames[0])
	w.frames = w.frames[1:]
	return 0, n, nil
}

// TestLoginOnTheStaticFallback logs in to Redfish over TCP and TLS from a host
// on the same cable, on a network without a DHCP server.
func TestLoginOnTheStaticFallback(t *testing.T) {
	const password = "correct horse battery"
	hasher, err := passhash.New(passhash.Config{Time: 1, MemoryKiB: 8})
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := auth.NewAccountsWith(&auth.Memory{}, hasher)
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.Create("admin", password, auth.Administrator); err != nil {
		t.Fatal(err)
	}
	handler, err := redfishbmc.New(redfishtest.New().Config(), accounts)
	if err != nil {
		t.Fatal(err)
	}
	certConfig := pqtls.DefaultDeviceConfig("bmc")
	certConfig.NotBefore = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	certs, _, err := pqtls.Provision(certConfig)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	for _, c := range certs {
		x, err := x509.ParseCertificate(c.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		roots.AddCert(x)
	}

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		var running sync.WaitGroup
		defer running.Wait()
		defer cancel()

		cfg := addrConfig()
		bmc, err := netstack.New(netstack.Config{MAC: [6]byte{2, 0, 0, 0, 0, 1}, DHCPWait: cfg.DHCPWait, DHCPRetry: cfg.DHCPRetry})
		if err != nil {
			t.Fatal(err)
		}
		host, err := netstack.New(netstack.Config{MAC: [6]byte{2, 0, 0, 0, 0, 2}})
		if err != nil {
			t.Fatal(err)
		}
		if err := host.SetAddr(netip.MustParsePrefix("192.168.0.1/24")); err != nil {
			t.Fatal(err)
		}
		a, b := &wireEnd{mac: [6]byte{2, 0, 0, 0, 0, 1}}, &wireEnd{mac: [6]byte{2, 0, 0, 0, 0, 2}}
		a.out, b.out = b, a
		running.Go(func() { _ = bmc.Run(ctx, a) })
		running.Go(func() { _ = host.Run(ctx, b) })

		link := NewLinker(cfg, nil, nil)
		addr, stop := runAddresser(t, cfg, bmc, link)
		defer stop()
		setLinkUp(link)

		svcConfig := redfishbmc.DefaultServiceConfig()
		svcConfig.Handler, svcConfig.Accounts = handler, accounts
		svcConfig.Certificates = func() ([]tls.Certificate, error) { return certs, nil }
		svcConfig.WaitAddress = func(ctx context.Context) bool { return bmc.WaitReady(ctx).IsValid() }
		svcConfig.Listen = func(port int) (stdnet.Listener, error) {
			l, err := bmc.Socket(ctx, "tcp", syscall.AF_INET, syscall.SOCK_STREAM, &stdnet.TCPAddr{Port: port}, nil)
			if err != nil {
				return nil, err
			}
			return l.(stdnet.Listener), nil
		}
		svc, err := redfishbmc.NewService(svcConfig)
		if err != nil {
			t.Fatal(err)
		}
		running.Go(func() { _ = svc.Run(ctx) })

		time.Sleep(time.Minute)
		if st := addr.State(); st.Source != SourceStatic || bmc.Addr() != cfg.Static.Addr() {
			t.Fatalf("address %v, state %+v, want the static fallback", bmc.Addr(), st)
		}
		client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
			DisableKeepAlives: true,
			DialTLSContext: func(ctx context.Context, _, _ string) (stdnet.Conn, error) {
				c, err := host.Socket(ctx, "tcp", syscall.AF_INET, syscall.SOCK_STREAM, nil, &stdnet.TCPAddr{IP: cfg.Static.Addr().AsSlice(), Port: 443})
				if err != nil {
					return nil, err
				}
				tc := tls.Client(c.(stdnet.Conn), &tls.Config{
					ServerName: "bmc", RootCAs: roots, MinVersion: tls.VersionTLS13,
					// synctest's clock starts in 2000, before the certificate.
					Time: func() time.Time { return certConfig.NotBefore.Add(24 * time.Hour) },
				})
				return tc, tc.HandshakeContext(ctx)
			},
		}}
		resp, err := client.Post("https://bmc/redfish/v1/SessionService/Sessions", "application/json",
			bytes.NewBufferString(`{"UserName":"admin","Password":"`+password+`"}`))
		if err != nil {
			t.Fatalf("login on the static fallback: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Errorf("login = %d %s, want %d", resp.StatusCode, body, http.StatusCreated)
		}
	})
}
