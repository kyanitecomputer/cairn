// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"errors"
	"net/netip"
	"sync"
)

// ErrNoTarget is returned by [ARPProbe.Probe] when there is nobody to ask.
var ErrNoTarget = errors.New("net: no gateway to send ARP requests to")

// ARPProbe sends ARP requests for one address and counts the replies. A reply
// is a frame that crossed the wire in both directions, which makes it the
// simplest test of the RGMII timing that needs nothing but the gateway.
type ARPProbe struct {
	// Local returns the port's hardware and IPv4 address.
	Local func() (mac [6]byte, ip netip.Addr, ok bool)
	// Target returns the address to ask for, usually the gateway.
	Target func() netip.Addr
	// Send transmits a frame.
	Send func(frame []byte) error

	mu      sync.Mutex
	sent    uint64
	replies uint64
}

// Probe sends one ARP request.
func (a *ARPProbe) Probe() error {
	mac, ip, ok := a.Local()
	if !ok {
		return ErrNoAddress
	}
	target := a.Target()
	if !target.Is4() {
		return ErrNoTarget
	}
	if err := a.Send(buildARPRequest(mac, ip.As4(), target.As4())); err != nil {
		return err
	}
	a.mu.Lock()
	a.sent++
	a.mu.Unlock()
	return nil
}

// Counts returns the requests sent and the replies seen.
func (a *ARPProbe) Counts() (sent, replies uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sent, a.replies
}

// Observe counts a received frame if it is a reply, to us, from the target.
// It does not block.
func (a *ARPProbe) Observe(frame []byte) {
	m, ok := parseARP(frame)
	if !ok || m.Op != arpReply {
		return
	}
	mac, _, ok := a.Local()
	if !ok || m.TargetMAC != mac {
		return
	}
	if target := a.Target(); !target.Is4() || m.SenderIP != target.As4() {
		return
	}
	a.mu.Lock()
	a.replies++
	a.mu.Unlock()
}
