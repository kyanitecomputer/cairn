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

// Lease is a DHCP lease with the DNS servers the server named.
type Lease struct {
	netstack.Lease
	DNS []netip.Addr
}

// Stack is the part of the network stack that the address service uses.
type Stack interface {
	// DHCP asks for a lease until it gets one or ctx ends.
	DHCP(ctx context.Context) (Lease, error)
	// SetStatic gives the stack an address without a lease.
	SetStatic(prefix netip.Prefix) error
	// Release removes the address, so that DHCP starts from nothing. A
	// server's offer is addressed to the address it offers, which a stack
	// that holds another one does not accept.
	Release() error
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

	// Attempts counts the DHCP attempts since the link came up, and Failed
	// is set while the last ones got no answer.
	Attempts int
	Failed   bool
}

// Addresser gives the stack an address whenever the link comes up.
type Addresser struct {
	cfg   Config
	stack Stack
	link  LinkSource

	mu sync.Mutex
	st AddrState
}

// NewAddresser returns an address service for the link. cfg must be
// normalized.
func NewAddresser(cfg Config, stack Stack, link LinkSource) *Addresser {
	return &Addresser{cfg: cfg, stack: stack, link: link, st: AddrState{Source: SourceNone}}
}

// State returns a snapshot of the service.
func (a *Addresser) State() AddrState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.st
}

// Run waits for the link to come up and asks for a lease each time, until ctx
// ends. A link that went down and came back may be on another network, so the
// address it had is kept only until the new lease or the fallback replaces it.
func (a *Addresser) Run(ctx context.Context) error {
	var known uint64
	for ctx.Err() == nil {
		st := a.link.State()
		if !st.Up || st.UpCount == known {
			select {
			case <-ctx.Done():
			case <-a.link.Changes():
			}
			continue
		}
		known = st.UpCount
		a.acquire(ctx, known)
	}
	return ctx.Err()
}

// acquire runs DHCP attempts for link generation gen until one succeeds, the
// link changes or ctx ends. The static address applies once DHCPTimeout passed
// and DHCP goes on after it. The address of the earlier link goes first, as
// the new one may be another network.
func (a *Addresser) acquire(ctx context.Context, gen uint64) {
	a.release()
	start := time.Now()
	warned := false
	for attempts := 1; ctx.Err() == nil; attempts++ {
		if st := a.link.State(); !st.Up || st.UpCount != gen {
			return
		}
		attempt, cancel := context.WithTimeout(ctx, a.cfg.DHCPWait)
		lease, err := a.stack.DHCP(attempt)
		cancel()
		if err == nil {
			a.setLease(lease, attempts)
			return
		}
		waited := time.Since(start).Round(time.Second)
		slog.Warn("network: no DHCP lease yet", "attempt", attempts, "waited", waited, "err", err)
		a.noteFailure(attempts)
		if !warned && waited >= a.cfg.DHCPTimeout {
			warned = true
			a.fallback(waited)
		}
		if sleep(ctx, a.cfg.DHCPRetry) != nil {
			return
		}
	}
}

// release removes the address of an earlier link from the stack and the state.
func (a *Addresser) release() {
	a.mu.Lock()
	had := a.st.Source != SourceNone
	a.mu.Unlock()
	if !had {
		return
	}
	if err := a.stack.Release(); err != nil {
		slog.Warn("network: the address of the earlier link stays", "err", err)
		return
	}
	a.mu.Lock()
	a.st = AddrState{Source: SourceNone, Since: time.Now()}
	a.mu.Unlock()
}

// fallback says loudly that DHCP failed, and applies the static address if
// there is one. DHCP goes on either way.
func (a *Addresser) fallback(waited time.Duration) {
	if !a.cfg.Static.IsValid() {
		slog.Error("network: DHCP failed, no address; still trying", "waited", waited, "retry", a.cfg.DHCPRetry)
		return
	}
	if err := a.stack.SetStatic(a.cfg.Static); err != nil {
		slog.Error("network: DHCP failed and the static address cannot be applied", "addr", a.cfg.Static, "err", err)
		return
	}
	slog.Error("network: DHCP failed, using the static address; still trying DHCP",
		"waited", waited, "addr", a.cfg.Static, "retry", a.cfg.DHCPRetry)
	a.mu.Lock()
	a.st = AddrState{Source: SourceStatic, Prefix: a.cfg.Static, Since: time.Now(), Attempts: a.st.Attempts, Failed: true}
	a.mu.Unlock()
}

func (a *Addresser) noteFailure(attempts int) {
	a.mu.Lock()
	a.st.Attempts, a.st.Failed = attempts, true
	a.mu.Unlock()
}

func (a *Addresser) setLease(lease Lease, attempts int) {
	prefix := netip.PrefixFrom(lease.Addr, lease.SubnetBits)
	slog.Info("network: DHCP lease", "addr", prefix, "gateway", lease.Gateway, "dns", lease.DNS)
	a.mu.Lock()
	a.st = AddrState{
		Source: SourceDHCP, Prefix: prefix, Gateway: lease.Gateway, DNS: lease.DNS,
		Since: time.Now(), Attempts: attempts,
	}
	a.mu.Unlock()
}
