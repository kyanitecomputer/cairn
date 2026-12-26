// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net/netip"
	"testing"
)

func replyTo(req []byte, senderMAC [6]byte, senderIP [4]byte) []byte {
	m, _ := parseARP(req)
	f := buildARPRequest(senderMAC, senderIP, m.SenderIP)
	copy(f[0:6], m.SenderMAC[:])
	a := f[ethHeaderLen:]
	binary.BigEndian.PutUint16(a[6:], arpReply)
	copy(a[18:24], m.SenderMAC[:])
	return f
}

func TestARPProbe(t *testing.T) {
	var sent [][]byte
	target := pingGW
	p := &ARPProbe{
		Local:  func() ([6]byte, netip.Addr, bool) { return pingLocalMAC, pingLocalIP, true },
		Target: func() netip.Addr { return target },
		Send:   func(f []byte) error { sent = append(sent, bytes.Clone(f)); return nil },
	}
	if err := p.Probe(); err != nil {
		t.Fatal(err)
	}
	req := sent[0]
	if m, _ := parseARP(req); m.Op != arpRequest || m.TargetIP != pingGW.As4() || m.SenderIP != pingLocalIP.As4() {
		t.Fatalf("request = %+v", m)
	}

	tests := []struct {
		name  string
		frame []byte
		want  uint64
	}{
		{"reply from the gateway", replyTo(req, pingGWMAC, pingGW.As4()), 1},
		{"reply from another host", replyTo(req, pingGWMAC, [4]byte{10, 93, 128, 9}), 0},
		{"reply to somebody else", func() []byte {
			f := replyTo(req, pingGWMAC, pingGW.As4())
			f[ethHeaderLen+18] ^= 0xff
			return f
		}(), 0},
		{"a request is not a reply", req, 0},
		{"not ARP", echoOf(t, buildEchoRequest(pingLocalMAC, pingGWMAC, [4]byte{1}, [4]byte{2}, 1, 1, nil)), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := &ARPProbe{Local: p.Local, Target: p.Target, Send: p.Send}
			q.Observe(tt.frame)
			if _, got := q.Counts(); got != tt.want {
				t.Fatalf("replies = %d, want %d", got, tt.want)
			}
		})
	}
	if s, r := p.Counts(); s != 1 || r != 0 {
		t.Errorf("counts = %d, %d", s, r)
	}
}

func TestARPProbeErrors(t *testing.T) {
	errSend := errors.New("ring full")
	tests := []struct {
		name string
		p    *ARPProbe
		want error
	}{
		{"no address", &ARPProbe{
			Local:  func() ([6]byte, netip.Addr, bool) { return [6]byte{}, netip.Addr{}, false },
			Target: func() netip.Addr { return pingGW },
		}, ErrNoAddress},
		{"no gateway", &ARPProbe{
			Local:  func() ([6]byte, netip.Addr, bool) { return pingLocalMAC, pingLocalIP, true },
			Target: func() netip.Addr { return netip.Addr{} },
		}, ErrNoTarget},
		{"send fails", &ARPProbe{
			Local:  func() ([6]byte, netip.Addr, bool) { return pingLocalMAC, pingLocalIP, true },
			Target: func() netip.Addr { return pingGW },
			Send:   func([]byte) error { return errSend },
		}, errSend},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.p.Probe(); !errors.Is(err, tt.want) {
				t.Fatalf("Probe = %v, want %v", err, tt.want)
			}
			if s, _ := tt.p.Counts(); s != 0 {
				t.Errorf("%d requests counted for a failed probe", s)
			}
		})
	}
}
