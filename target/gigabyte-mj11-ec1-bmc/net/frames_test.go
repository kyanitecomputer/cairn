// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"bytes"
	"testing"
)

func TestInternetChecksum(t *testing.T) {
	tests := []struct {
		name string
		in   []byte
		want uint16
	}{
		{"RFC 1071 example", []byte{0x00, 0x01, 0xf2, 0x03, 0xf4, 0xf5, 0xf6, 0xf7}, 0x220d},
		{"empty", nil, 0xffff},
		{"odd length pads with zero", []byte{0x12, 0x34, 0x56}, ^uint16(0x1234 + 0x5600)},
		{"all ones folds", []byte{0xff, 0xff, 0xff, 0xff}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := internetChecksum(tt.in); got != tt.want {
				t.Fatalf("checksum = %#04x, want %#04x", got, tt.want)
			}
		})
	}
}

func TestEchoRoundTrip(t *testing.T) {
	src, dst := [4]byte{10, 0, 0, 2}, [4]byte{10, 0, 0, 1}
	req := buildEchoRequest(pingLocalMAC, pingGWMAC, src, dst, 0x1234, 77, []byte("hello"))
	if _, ok := parseEchoReply(req); ok {
		t.Fatal("a request parsed as a reply")
	}
	got, ok := parseEchoReply(echoOf(t, req))
	want := echoReply{Src: dst, Dst: src, ID: 0x1234, Seq: 77}
	if !ok || got != want {
		t.Fatalf("parseEchoReply = %+v, %v; want %+v", got, ok, want)
	}
}

func TestParseEchoReplyRejects(t *testing.T) {
	good := echoOf(t, buildEchoRequest(pingLocalMAC, pingGWMAC, [4]byte{10, 0, 0, 2}, [4]byte{10, 0, 0, 1}, 1, 1, []byte("12345678")))
	tests := []struct {
		name   string
		mutate func(f []byte) []byte
	}{
		{"truncated", func(f []byte) []byte { return f[:30] }},
		{"not IPv4", func(f []byte) []byte { f[12], f[13] = 0x86, 0xdd; return f }},
		{"IP version", func(f []byte) []byte { f[ethHeaderLen] = 0x65; return f }},
		{"short header length", func(f []byte) []byte { f[ethHeaderLen] = 0x44; return f }},
		{"total length past the frame", func(f []byte) []byte { f[ethHeaderLen+3] += 50; return f }},
		{"fragment", func(f []byte) []byte { f[ethHeaderLen+6] = 0x20; return f }},
		{"not ICMP", func(f []byte) []byte { f[ethHeaderLen+9] = 17; return f }},
		{"IP checksum", func(f []byte) []byte { f[ethHeaderLen+10] ^= 1; return f }},
		{"ICMP checksum", func(f []byte) []byte { f[len(f)-1] ^= 1; return f }},
		{"ICMP code", func(f []byte) []byte { f[ethHeaderLen+ipv4HeaderLen+1] = 1; return f }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, ok := parseEchoReply(tt.mutate(bytes.Clone(good))); ok {
				t.Fatal("accepted")
			}
		})
	}
	if _, ok := parseEchoReply(good); !ok {
		t.Fatal("the unmodified reply is rejected")
	}
}

func TestARPRoundTrip(t *testing.T) {
	f := buildARPRequest(pingLocalMAC, [4]byte{10, 0, 0, 2}, [4]byte{10, 0, 0, 1})
	if !bytes.Equal(f[:6], bytes.Repeat([]byte{0xff}, 6)) {
		t.Errorf("destination %x is not broadcast", f[:6])
	}
	m, ok := parseARP(f)
	want := arpMessage{Op: arpRequest, SenderMAC: pingLocalMAC, SenderIP: [4]byte{10, 0, 0, 2}, TargetIP: [4]byte{10, 0, 0, 1}}
	if !ok || m != want {
		t.Fatalf("parseARP = %+v, %v; want %+v", m, ok, want)
	}
	for _, bad := range [][]byte{f[:20], append(bytes.Clone(f[:12]), 0x08, 0x00, 0, 0)} {
		if _, ok := parseARP(bad); ok {
			t.Errorf("accepted %x", bad)
		}
	}
}

func FuzzParseFrames(f *testing.F) {
	f.Add(buildEchoRequest(pingLocalMAC, pingGWMAC, [4]byte{10, 0, 0, 2}, [4]byte{10, 0, 0, 1}, 1, 1, []byte("x")))
	f.Add(buildARPRequest(pingLocalMAC, [4]byte{10, 0, 0, 2}, [4]byte{10, 0, 0, 1}))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, frame []byte) {
		if _, ok := parseEchoReply(frame); ok && len(frame) < ethHeaderLen+ipv4HeaderLen+icmpHeaderLen {
			t.Fatalf("accepted a %d byte frame", len(frame))
		}
		_, _ = parseARP(frame)
	})
}
