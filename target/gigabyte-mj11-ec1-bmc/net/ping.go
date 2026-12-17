// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"time"
)

// Errors returned by [Pinger.Ping].
var (
	// ErrNoAddress is returned before the port has an IP address.
	ErrNoAddress = errors.New("net: no IP address yet")
	// ErrNoReply is returned when no echo reply came in time.
	ErrNoReply = errors.New("net: no echo reply")
)

// pingPayloadLen makes a 64 byte ICMP message, like ping(8).
const pingPayloadLen = 56

// Pinger sends ICMP echo requests as frames of its own and matches the echo
// replies in the frames the MAC receives. It does this next to the network
// stack instead of through it: the stack's blocking ping gives up on its first
// poll (it takes the request out of its table whether or not the reply is
// in), so it cannot work.
type Pinger struct {
	// Local returns the port's hardware and IPv4 address, and whether it has
	// an address yet.
	Local func() (mac [6]byte, ip netip.Addr, ok bool)
	// NextHop returns the hardware address to send a packet for dst to: dst's
	// own on the local network, the gateway's otherwise.
	NextHop func(dst netip.Addr) ([6]byte, error)
	// Send transmits a frame.
	Send func(frame []byte) error
	// Now is the clock. Default [time.Now].
	Now func() time.Time

	mu      sync.Mutex
	seq     uint16
	waiting map[uint16]*pingWait
}

type pingWait struct {
	from [4]byte
	done chan struct{}
}

// pingID identifies this program's echo requests among those of others.
const pingID = 0x4a43

// Ping sends one echo request to dst and waits up to timeout for the reply,
// which it returns the round-trip time of.
func (p *Pinger) Ping(dst netip.Addr, timeout time.Duration) (time.Duration, error) {
	mac, src, ok := p.Local()
	if !ok {
		return 0, ErrNoAddress
	}
	if !dst.Is4() {
		return 0, fmt.Errorf("net: %s is not an IPv4 address", dst)
	}
	hop, err := p.NextHop(dst)
	if err != nil {
		return 0, err
	}

	w := &pingWait{from: dst.As4(), done: make(chan struct{})}
	p.mu.Lock()
	p.seq++
	seq := p.seq
	if p.waiting == nil {
		p.waiting = make(map[uint16]*pingWait)
	}
	p.waiting[seq] = w
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.waiting, seq)
		p.mu.Unlock()
	}()

	payload := make([]byte, pingPayloadLen)
	for i := range payload {
		payload[i] = byte(i)
	}
	start := p.now()
	if err := p.Send(buildEchoRequest(mac, hop, src.As4(), dst.As4(), pingID, seq, payload)); err != nil {
		return 0, fmt.Errorf("net: send echo request: %w", err)
	}

	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-w.done:
		return p.now().Sub(start), nil
	case <-t.C:
		return 0, fmt.Errorf("%w from %s within %s", ErrNoReply, dst, timeout)
	}
}

// Observe looks at a frame the MAC received, and completes the ping that it is
// the reply to, if any. It does not block.
func (p *Pinger) Observe(frame []byte) {
	r, ok := parseEchoReply(frame)
	if !ok || r.ID != pingID {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if w := p.waiting[r.Seq]; w != nil && w.from == r.Src {
		select {
		case <-w.done:
		default:
			close(w.done)
		}
	}
}

func (p *Pinger) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}
