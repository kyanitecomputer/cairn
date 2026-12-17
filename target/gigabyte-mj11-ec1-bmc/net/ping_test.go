// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net/netip"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

var (
	pingLocalMAC = [6]byte{0x02, 0, 0, 0, 0, 2}
	pingGWMAC    = [6]byte{0x9c, 0x05, 0xd6, 0x48, 0xe6, 0x2e}
	pingLocalIP  = netip.MustParseAddr("10.93.128.126")
	pingGW       = netip.MustParseAddr("10.93.128.1")
)

// echoOf turns an echo request frame into the reply that a host would send
// back: addresses swapped, type changed, checksums recomputed.
func echoOf(t *testing.T, req []byte) []byte {
	t.Helper()
	rep := bytes.Clone(req)
	copy(rep[0:6], req[6:12])
	copy(rep[6:12], req[0:6])
	ip := rep[ethHeaderLen:]
	copy(ip[12:16], req[ethHeaderLen+16:ethHeaderLen+20])
	copy(ip[16:20], req[ethHeaderLen+12:ethHeaderLen+16])
	binary.BigEndian.PutUint16(ip[10:], 0)
	binary.BigEndian.PutUint16(ip[10:], internetChecksum(ip[:ipv4HeaderLen]))
	icmp := ip[ipv4HeaderLen:]
	icmp[0] = icmpEchoReply
	binary.BigEndian.PutUint16(icmp[2:], 0)
	binary.BigEndian.PutUint16(icmp[2:], internetChecksum(icmp))
	return rep
}

// newTestPinger returns a pinger whose frames go to respond, which may call
// Observe with a reply.
func newTestPinger(respond func(p *Pinger, req []byte)) (*Pinger, *[][]byte) {
	var mu sync.Mutex
	var sent [][]byte
	p := &Pinger{
		Local:   func() ([6]byte, netip.Addr, bool) { return pingLocalMAC, pingLocalIP, true },
		NextHop: func(netip.Addr) ([6]byte, error) { return pingGWMAC, nil },
	}
	p.Send = func(f []byte) error {
		mu.Lock()
		sent = append(sent, bytes.Clone(f))
		mu.Unlock()
		respond(p, f)
		return nil
	}
	return p, &sent
}

// TestPingWaitsForTheReply is the case the stack's own ping fails: the reply
// arrives some time after the request, and the ping must wait for it.
func TestPingWaitsForTheReply(t *testing.T) {
	for _, delay := range []time.Duration{0, time.Millisecond, 7 * time.Millisecond, 900 * time.Millisecond} {
		t.Run(delay.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, sent := newTestPinger(func(p *Pinger, req []byte) {
					reply := echoOf(t, req)
					time.AfterFunc(delay, func() { p.Observe(reply) })
				})
				rtt, err := p.Ping(pingGW, time.Second)
				if err != nil {
					t.Fatalf("Ping = %v", err)
				}
				if rtt != delay {
					t.Errorf("rtt = %v, want %v", rtt, delay)
				}
				if len(*sent) != 1 {
					t.Errorf("%d frames sent, want 1", len(*sent))
				}
			})
		})
	}
}

func TestPingFailures(t *testing.T) {
	tests := []struct {
		name    string
		respond func(t *testing.T, p *Pinger, req []byte)
		want    error
	}{
		{"silence", func(*testing.T, *Pinger, []byte) {}, ErrNoReply},
		{"reply of another ping", func(t *testing.T, p *Pinger, req []byte) {
			rep := echoOf(t, req)
			binary.BigEndian.PutUint16(rep[ethHeaderLen+ipv4HeaderLen+6:], 999)
			binary.BigEndian.PutUint16(rep[ethHeaderLen+ipv4HeaderLen+2:], 0)
			binary.BigEndian.PutUint16(rep[ethHeaderLen+ipv4HeaderLen+2:], internetChecksum(rep[ethHeaderLen+ipv4HeaderLen:]))
			p.Observe(rep)
		}, ErrNoReply},
		{"reply from another host", func(t *testing.T, p *Pinger, req []byte) {
			rep := echoOf(t, req)
			rep[ethHeaderLen+15]++
			binary.BigEndian.PutUint16(rep[ethHeaderLen+10:], 0)
			binary.BigEndian.PutUint16(rep[ethHeaderLen+10:], internetChecksum(rep[ethHeaderLen:ethHeaderLen+ipv4HeaderLen]))
			p.Observe(rep)
		}, ErrNoReply},
		{"corrupt reply", func(t *testing.T, p *Pinger, req []byte) {
			rep := echoOf(t, req)
			rep[len(rep)-1] ^= 0xff
			p.Observe(rep)
		}, ErrNoReply},
		{"our own request echoed back", func(t *testing.T, p *Pinger, req []byte) { p.Observe(req) }, ErrNoReply},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, _ := newTestPinger(func(p *Pinger, req []byte) { tt.respond(t, p, req) })
				start := time.Now()
				if _, err := p.Ping(pingGW, 2*time.Second); !errors.Is(err, tt.want) {
					t.Fatalf("Ping = %v, want %v", err, tt.want)
				}
				if got := time.Since(start); got != 2*time.Second {
					t.Errorf("gave up after %v, want the timeout", got)
				}
			})
		})
	}
}

func TestPingErrors(t *testing.T) {
	errHop := errors.New("no ARP reply")
	errSend := errors.New("ring full")
	tests := []struct {
		name  string
		setup func(p *Pinger)
		dst   netip.Addr
		want  error
	}{
		{"no address", func(p *Pinger) {
			p.Local = func() ([6]byte, netip.Addr, bool) { return [6]byte{}, netip.Addr{}, false }
		}, pingGW, ErrNoAddress},
		{"next hop unknown", func(p *Pinger) {
			p.NextHop = func(netip.Addr) ([6]byte, error) { return [6]byte{}, errHop }
		}, pingGW, errHop},
		{"send fails", func(p *Pinger) { p.Send = func([]byte) error { return errSend } }, pingGW, errSend},
		{"IPv6 target", func(*Pinger) {}, netip.MustParseAddr("fe80::1"), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, _ := newTestPinger(func(*Pinger, []byte) {})
			tt.setup(p)
			_, err := p.Ping(tt.dst, time.Millisecond)
			if err == nil || tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("Ping = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestPingLateReplyDoesNotCompleteTheNextPing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var first []byte
		p, _ := newTestPinger(func(p *Pinger, req []byte) {
			if first == nil {
				first = echoOf(t, req) // never delivered in time
				return
			}
			p.Observe(first) // the late reply of the first request
		})
		if _, err := p.Ping(pingGW, time.Second); !errors.Is(err, ErrNoReply) {
			t.Fatalf("first ping = %v", err)
		}
		if _, err := p.Ping(pingGW, time.Second); !errors.Is(err, ErrNoReply) {
			t.Fatalf("second ping = %v, want the stale reply ignored", err)
		}
		p.Observe(first) // nobody waits any more: must not panic or block
	})
}

func TestPingRequestFrame(t *testing.T) {
	var got []byte
	p, _ := newTestPinger(func(p *Pinger, req []byte) { got = req })
	_, _ = p.Ping(pingGW, time.Millisecond)

	if !bytes.Equal(got[0:6], pingGWMAC[:]) || !bytes.Equal(got[6:12], pingLocalMAC[:]) {
		t.Errorf("MACs %x > %x", got[6:12], got[0:6])
	}
	ip := got[ethHeaderLen:]
	if internetChecksum(ip[:ipv4HeaderLen]) != 0 || internetChecksum(ip[ipv4HeaderLen:]) != 0 {
		t.Error("bad checksum in the request")
	}
	if !bytes.Equal(ip[12:16], pingLocalIP.AsSlice()) || !bytes.Equal(ip[16:20], pingGW.AsSlice()) {
		t.Errorf("addresses %x > %x", ip[12:16], ip[16:20])
	}
	if len(got) != ethHeaderLen+ipv4HeaderLen+icmpHeaderLen+pingPayloadLen {
		t.Errorf("frame is %d bytes", len(got))
	}
}
