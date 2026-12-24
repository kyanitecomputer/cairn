// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"context"
	"log/slog"
	"net/netip"
	"sync"
	"time"

	"src.kyanite.computer/core/netstack"
)

// Address sources.
const (
	SourceNone   = "none"
	SourceDHCP   = "dhcp"
	SourceStatic = "static"
)

// Stack is the part of the network stack that the address service uses, see
// [netstack.Stack].
type Stack interface {
	// DHCP gets a lease and keeps it until ctx ends. It calls notify for each
	// change.
	DHCP(ctx context.Context, notify func(netstack.LeaseEvent)) error
	// SetAddr sets an address without a lease, or removes the address if
	// prefix is zero.
	SetAddr(prefix netip.Prefix) error
}

// AddrState is a snapshot of the address service.
type AddrState struct {
	// Source is where Prefix came from: [SourceNone], [SourceDHCP] or
	// [SourceStatic].
	Source  string
	Prefix  netip.Prefix
	Gateway netip.Addr
	DNS     []netip.Addr
	Since   time.Time

	// Server gave the DHCP lease, which ends LeaseTime after Leased, when it
	// was given or last renewed. A LeaseTime of zero does not end. Renewals
	// counts how often it was renewed.
	Server    netip.Addr
	LeaseTime time.Duration
	Leased    time.Time
	Renewals  int

	// Attempts counts the DHCP attempts since the link came up or the lease
	// was lost, and Failed is set while the last ones got no answer.
	Attempts int
	Failed   bool
}

// Addresser gives the stack an address whenever the link comes up, and keeps
// its lease.
type Addresser struct {
	cfg   Config
	stack Stack
	link  LinkSource
	wake  chan struct{}

	mu sync.Mutex
	st AddrState
	// up and gen are the link as Watch last saw it, and cancel stops the DHCP
	// that runs for it.
	up     bool
	gen    uint64
	cancel context.CancelFunc
}

// NewAddresser returns an address service for the link. cfg must be
// normalized.
func NewAddresser(cfg Config, stack Stack, link LinkSource) *Addresser {
	return &Addresser{
		cfg: cfg, stack: stack, link: link, wake: make(chan struct{}, 1),
		st: AddrState{Source: SourceNone}, cancel: func() {},
	}
}

// State returns a snapshot of the service.
func (a *Addresser) State() AddrState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.st
}

// Watch follows the link for Run until ctx ends, and stops the DHCP of a link
// that is gone. It is a service of its own as Run is busy with DHCP.
func (a *Addresser) Watch(ctx context.Context) error {
	for {
		st := a.link.State()
		a.mu.Lock()
		if st.Up != a.up || st.UpCount != a.gen {
			a.up, a.gen = st.Up, st.UpCount
			a.cancel()
		}
		a.mu.Unlock()
		select {
		case a.wake <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-a.link.Changes():
		}
	}
}

// Run gets and keeps a lease each time the link comes up, until ctx ends. A
// link that went down and came back may be on another network, so the address
// it had is kept only until then, or until its lease ends.
func (a *Addresser) Run(ctx context.Context) error {
	var known uint64
	for ctx.Err() == nil {
		session, gen, ok := a.session(ctx, known)
		if !ok {
			a.idle(ctx)
			continue
		}
		known = gen
		a.release()
		d := dhcp{Addresser: a, start: time.Now()}
		_ = a.stack.DHCP(session, d.notify) // It ends with the link or ctx.
	}
	return ctx.Err()
}

// session returns a context that ends with the current link, and the
// generation of that link. It reports false if the link is down or known.
func (a *Addresser) session(ctx context.Context, known uint64) (context.Context, uint64, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.up || a.gen == known {
		return nil, 0, false
	}
	a.cancel()
	ctx, a.cancel = context.WithCancel(ctx)
	return ctx, a.gen, true
}

// idle waits for a change of the link, and removes the address if its lease
// ends meanwhile.
func (a *Addresser) idle(ctx context.Context) {
	var end <-chan time.Time
	if st := a.State(); st.Source == SourceDHCP && st.LeaseTime > 0 {
		t := time.NewTimer(time.Until(st.Leased.Add(st.LeaseTime)))
		defer t.Stop()
		end = t.C
	}
	select {
	case <-ctx.Done():
	case <-a.wake:
	case <-end:
		slog.Warn("network: the DHCP lease ended with the link down", "addr", a.State().Prefix)
		a.release()
	}
}

// release removes the address of an earlier link from the stack and the state.
func (a *Addresser) release() {
	if a.State().Source == SourceNone {
		return
	}
	if err := a.stack.SetAddr(netip.Prefix{}); err != nil {
		slog.Warn("network: the address of the earlier link stays", "err", err)
		return
	}
	a.setState(AddrState{Source: SourceNone, Since: time.Now()})
}

func (a *Addresser) setState(st AddrState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.st = st
}

// dhcp follows the DHCP of one link.
type dhcp struct {
	*Addresser
	// start is when the link came up or the lease was lost.
	start  time.Time
	warned bool
}

func (d *dhcp) notify(ev netstack.LeaseEvent) {
	switch ev.Change {
	case netstack.LeaseAcquired:
		d.setLease(ev.Lease, false)
	case netstack.LeaseRenewed:
		d.setLease(ev.Lease, true)
	case netstack.LeaseFailed:
		d.failed(ev)
	case netstack.LeaseLost:
		slog.Error("network: DHCP lease lost, asking for a new one", "addr", ev.Lease.Addr, "server", ev.Lease.Server, "err", ev.Err)
		d.start, d.warned = time.Now(), false
		d.setState(AddrState{Source: SourceNone, Since: d.start})
	}
}

// failed notes a failed attempt. The static address applies once DHCPTimeout
// passed without a lease, and DHCP goes on after it.
func (d *dhcp) failed(ev netstack.LeaseEvent) {
	st := d.State()
	st.Failed = true
	if st.Source == SourceDHCP {
		d.setState(st)
		slog.Warn("network: DHCP lease not renewed yet", "addr", st.Prefix,
			"left", time.Until(st.Leased.Add(st.LeaseTime)).Round(time.Second), "err", ev.Err)
		return
	}
	st.Attempts++
	d.setState(st)
	waited := time.Since(d.start).Round(time.Second)
	slog.Warn("network: no DHCP lease yet", "attempt", st.Attempts, "waited", waited, "err", ev.Err)
	if !d.warned && waited >= d.cfg.DHCPTimeout {
		d.warned = true
		d.fallback(waited)
	}
}

// fallback says loudly that DHCP failed, and applies the static address if
// there is one. DHCP goes on either way.
func (d *dhcp) fallback(waited time.Duration) {
	if !d.cfg.Static.IsValid() {
		slog.Error("network: DHCP failed, no address; still trying", "waited", waited, "retry", d.cfg.DHCPRetry)
		return
	}
	if err := d.stack.SetAddr(d.cfg.Static); err != nil {
		slog.Error("network: DHCP failed and the static address cannot be applied", "addr", d.cfg.Static, "err", err)
		return
	}
	slog.Error("network: DHCP failed, using the static address; still trying DHCP",
		"waited", waited, "addr", d.cfg.Static, "retry", d.cfg.DHCPRetry)
	d.setState(AddrState{Source: SourceStatic, Prefix: d.cfg.Static, Since: time.Now(), Attempts: d.State().Attempts, Failed: true})
}

// setLease takes over a new or a renewed lease.
func (d *dhcp) setLease(lease netstack.Lease, renewed bool) {
	prev := d.State()
	st := AddrState{
		Source: SourceDHCP, Prefix: netip.PrefixFrom(lease.Addr, lease.SubnetBits),
		Gateway: lease.Gateway, DNS: lease.DNS, Since: time.Now(),
		Server: lease.Server, LeaseTime: lease.Time, Leased: lease.Start,
		Attempts: prev.Attempts + 1,
	}
	if !renewed {
		d.setState(st)
		slog.Info("network: DHCP lease", "addr", st.Prefix, "gateway", st.Gateway, "dns", st.DNS,
			"server", st.Server, "lease_time", st.LeaseTime)
		return
	}
	st.Attempts, st.Renewals = prev.Attempts, prev.Renewals+1
	if st.Prefix == prev.Prefix {
		st.Since = prev.Since
	} else {
		slog.Warn("network: the DHCP server changed the address", "addr", st.Prefix, "was", prev.Prefix)
	}
	d.setState(st)
	slog.Info("network: DHCP lease renewed", "addr", st.Prefix, "server", st.Server,
		"lease_time", st.LeaseTime, "renewals", st.Renewals)
}
