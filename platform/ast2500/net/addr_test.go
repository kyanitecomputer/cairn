// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/core/netstack"
)

// fakeStack plays core's DHCP: it makes attempts until answer has a lease, and
// then reports what a test sends to events.
type fakeStack struct {
	cfg Config

	mu        sync.Mutex
	attempts  int
	staticErr error
	// addrs are the calls of SetAddr, and before the number of the attempt that
	// each preceded.
	addrs  []netip.Prefix
	before []int
	// answer returns the lease of attempt n (from 1), nil if the server is
	// silent.
	answer func(n int) *netstack.Lease
	events chan netstack.LeaseEvent
	// ends makes DHCP return at once.
	ends bool
}

func newFakeStack(cfg Config, answer func(n int) *netstack.Lease) *fakeStack {
	return &fakeStack{cfg: cfg, answer: answer, events: make(chan netstack.LeaseEvent)}
}

func (s *fakeStack) DHCP(ctx context.Context, notify func(netstack.LeaseEvent)) error {
	for {
		s.mu.Lock()
		s.attempts++
		lease := s.answer(s.attempts)
		s.mu.Unlock()
		if s.ends {
			return errors.New("ended")
		}
		if lease == nil {
			if err := sleep(ctx, s.cfg.DHCPWait); err != nil {
				return err
			}
			notify(netstack.LeaseEvent{Change: netstack.LeaseFailed, Err: errors.New("no answer")})
			if err := sleep(ctx, s.cfg.DHCPRetry-s.cfg.DHCPWait); err != nil {
				return err
			}
			continue
		}
		l := *lease
		l.Start = time.Now()
		notify(netstack.LeaseEvent{Change: netstack.LeaseAcquired, Lease: l})
		for lost := false; !lost; {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case ev := <-s.events:
				ev.Lease.Start = time.Now()
				notify(ev)
				lost = ev.Change == netstack.LeaseLost
			}
		}
	}
}

func (s *fakeStack) SetAddr(p netip.Prefix) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.IsValid() && s.staticErr != nil {
		return s.staticErr
	}
	s.addrs = append(s.addrs, p)
	s.before = append(s.before, s.attempts+1)
	return nil
}

func (s *fakeStack) calls() []netip.Prefix {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.addrs)
}

func (s *fakeStack) attemptCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attempts
}

var (
	leaseA = &netstack.Lease{
		Addr: netip.MustParseAddr("10.1.2.3"), Gateway: netip.MustParseAddr("10.1.2.1"), SubnetBits: 24,
		DNS: dnsServers, Server: netip.MustParseAddr("10.1.2.1"), Time: 10 * time.Minute,
	}
	staticPrefix = netip.MustParsePrefix("192.168.0.2/24")
	dnsServers   = []netip.Addr{netip.MustParseAddr("10.1.2.53")}
)

func silent(int) *netstack.Lease { return nil }

func always(int) *netstack.Lease { return leaseA }

// setLinkUp makes the linker report the link as up, as a new link.
func setLinkUp(l *Linker) {
	l.update(func(st *LinkState) { st.Up, st.UpCount, st.Changes = true, st.UpCount+1, st.Changes+1 })
}

func setLinkDown(l *Linker) {
	l.update(func(st *LinkState) { st.Up, st.Changes = false, st.Changes+1 })
}

func addrConfig() Config {
	cfg := testConfig()
	cfg.DHCPWait = 4 * time.Second
	cfg.DHCPRetry = 5 * time.Second
	cfg.DHCPTimeout = 30 * time.Second
	cfg.Static = staticPrefix
	return cfg
}

// runAddresser starts the services on a link and returns the address service
// with a function that stops them.
func runAddresser(t *testing.T, cfg Config, stack Stack, link LinkSource) (*Addresser, func()) {
	t.Helper()
	a := NewAddresser(cfg, stack, link)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- a.Run(ctx) }()
	go func() { done <- a.Watch(ctx) }()
	return a, func() {
		cancel()
		for range 2 {
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("service = %v", err)
			}
		}
	}
}

func TestAddresserWaitsForTheLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := addrConfig()
		stack, l := newFakeStack(cfg, always), NewLinker(cfg, nil, nil)
		a, stop := runAddresser(t, cfg, stack, l)
		defer stop()

		time.Sleep(time.Minute)
		if stack.attemptCount() != 0 || a.State().Source != SourceNone {
			t.Fatalf("addressed with the link down: %d attempts, %+v", stack.attemptCount(), a.State())
		}
		setLinkUp(l)
		synctest.Wait()
		st := a.State()
		if st.Source != SourceDHCP || st.Prefix != netip.MustParsePrefix("10.1.2.3/24") || st.Gateway != leaseA.Gateway || !slices.Equal(st.DNS, dnsServers) {
			t.Errorf("state = %+v, want the lease", st)
		}
		if st.Server != leaseA.Server || st.LeaseTime != 10*time.Minute || !st.Leased.Equal(time.Now()) || st.Renewals != 0 {
			t.Errorf("state = %+v, want the server and the time of the lease", st)
		}
		if got := stack.calls(); len(got) != 0 {
			t.Errorf("addresses set with a lease: %v", got)
		}
	})
}

func TestAddresserFallsBackToStaticAndKeepsAsking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The server answers on the 12th attempt, long after the fallback.
		cfg := addrConfig()
		stack := newFakeStack(cfg, func(n int) *netstack.Lease {
			if n >= 12 {
				return leaseA
			}
			return nil
		})
		l := NewLinker(cfg, nil, nil)
		a, stop := runAddresser(t, cfg, stack, l)
		defer stop()

		setLinkUp(l)
		time.Sleep(25 * time.Second)
		if got := a.State().Source; got != SourceNone {
			t.Errorf("source after 25 s = %s, want none", got)
		}
		time.Sleep(15 * time.Second)
		if st := a.State(); st.Source != SourceStatic || st.Prefix != staticPrefix {
			t.Errorf("state after 40 s = %+v, want the static address", st)
		} else if !st.Failed || st.Attempts < 2 {
			t.Errorf("static state %+v does not say that DHCP failed", st)
		}
		time.Sleep(5 * time.Minute)
		if st := a.State(); st.Source != SourceDHCP || st.Failed || st.Attempts != 12 {
			t.Errorf("state after the server answered = %+v, want DHCP on attempt 12", st)
		}
		if got := stack.calls(); !slices.Equal(got, []netip.Prefix{staticPrefix}) {
			t.Errorf("addresses set = %v, want the static one once and never none", got)
		}
	})
}

func TestAddresserWithoutStaticOnlyWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := addrConfig()
		cfg.Static = netip.Prefix{}
		stack, l := newFakeStack(cfg, silent), NewLinker(cfg, nil, nil)
		a, stop := runAddresser(t, cfg, stack, l)
		defer stop()

		setLinkUp(l)
		time.Sleep(10 * time.Minute)
		if a.State().Source != SourceNone || len(stack.calls()) != 0 {
			t.Errorf("state = %+v, addresses %v; want nothing applied", a.State(), stack.calls())
		}
		if stack.attemptCount() < 10 {
			t.Errorf("%d DHCP attempts in 10 minutes, want it to keep trying", stack.attemptCount())
		}
	})
}

func TestAddresserStaticFailureIsNotFinal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := addrConfig()
		stack, l := newFakeStack(cfg, silent), NewLinker(cfg, nil, nil)
		stack.staticErr = errors.New("no such stack")
		a, stop := runAddresser(t, cfg, stack, l)
		defer stop()

		setLinkUp(l)
		time.Sleep(2 * time.Minute)
		if a.State().Source != SourceNone {
			t.Errorf("source = %s, want none after a failed static apply", a.State().Source)
		}
	})
}

func TestAddresserStopsWhenTheLinkDrops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := addrConfig()
		stack, l := newFakeStack(cfg, silent), NewLinker(cfg, nil, nil)
		a, stop := runAddresser(t, cfg, stack, l)
		defer stop()

		setLinkUp(l)
		time.Sleep(20 * time.Second)
		setLinkDown(l)
		synctest.Wait()
		attempts := stack.attemptCount()
		time.Sleep(5 * time.Minute)
		if got := stack.attemptCount(); got != attempts {
			t.Errorf("%d DHCP attempts with the link down, want none", got-attempts)
		}
		if a.State().Source != SourceNone {
			t.Errorf("source = %s, want none: the fallback timer restarts with the link", a.State().Source)
		}
	})
}

func TestAddresserAsksAgainOnANewLink(t *testing.T) {
	leaseB := &netstack.Lease{Addr: netip.MustParseAddr("172.16.0.9"), SubnetBits: 16}
	tests := []struct {
		name string
		// lose and regain move the management address to another network. The
		// first one is behind the dedicated port, or behind the shared one.
		mode         Mode
		onShared     bool
		lose, regain func(dedicated, shared *fakeLink)
	}{
		{
			name: "cable", mode: ModeDedicated,
			lose:   func(d, _ *fakeLink) { d.set(false) },
			regain: func(d, _ *fakeLink) { d.set(true) },
		},
		{
			name: "failover to the shared port", mode: ModeFailover,
			lose:   func(d, _ *fakeLink) { d.set(false) },
			regain: func(_, s *fakeLink) { s.set(true) },
		},
		{
			name: "back to the dedicated port with the shared one up", mode: ModeFailover, onShared: true,
			lose:   func(_, _ *fakeLink) {},
			regain: func(d, _ *fakeLink) { d.set(true) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cfg := addrConfig()
				leases := []*netstack.Lease{leaseA, leaseB}
				stack := newFakeStack(cfg, func(n int) *netstack.Lease { return leases[n-1] })
				dedicated, shared := newFakeLink(), newFakeLink()
				sel := NewSelector(tt.mode, dedicated, shared)
				go func() { _ = sel.Run(t.Context()) }()
				a, stop := runAddresser(t, cfg, stack, sel)
				defer stop()

				if tt.onShared {
					shared.set(true)
				} else {
					dedicated.set(true)
				}
				synctest.Wait()
				if got := a.State().Prefix; got != netip.MustParsePrefix("10.1.2.3/24") {
					t.Fatalf("first lease = %s", got)
				}
				tt.lose(dedicated, shared)
				synctest.Wait()
				if got := a.State().Prefix; got != netip.MustParsePrefix("10.1.2.3/24") {
					t.Errorf("address after the link dropped = %s, want it kept", got)
				}
				tt.regain(dedicated, shared)
				synctest.Wait()
				if got := a.State().Prefix; got != netip.MustParsePrefix("172.16.0.9/16") {
					t.Errorf("address on the new link = %s, want the new lease", got)
				}
				// The address of the first link goes before the second attempt.
				if !slices.Equal(stack.calls(), []netip.Prefix{{}}) || !slices.Equal(stack.before, []int{2}) {
					t.Errorf("addresses set = %v before attempts %v, want none before 2", stack.calls(), stack.before)
				}
			})
		})
	}
}

func TestAddresserFollowsTheLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := addrConfig()
		var silentNow atomic.Bool
		stack := newFakeStack(cfg, func(int) *netstack.Lease {
			if silentNow.Load() {
				return nil
			}
			return leaseA
		})
		l := NewLinker(cfg, nil, nil)
		a, stop := runAddresser(t, cfg, stack, l)
		defer stop()
		setLinkUp(l)
		synctest.Wait()
		first := a.State()

		send := func(change netstack.LeaseChange, lease netstack.Lease) AddrState {
			time.Sleep(5 * time.Minute)
			stack.events <- netstack.LeaseEvent{Change: change, Lease: lease, Err: errors.New("no answer")}
			synctest.Wait()
			return a.State()
		}
		st := send(netstack.LeaseRenewed, *leaseA)
		if st.Renewals != 1 || !st.Since.Equal(first.Since) || !st.Leased.Equal(time.Now()) || st.Prefix != first.Prefix {
			t.Errorf("state after a renewal = %+v, want the address of %s", st, first.Since)
		}
		st = send(netstack.LeaseFailed, *leaseA)
		if st.Source != SourceDHCP || !st.Failed || st.Prefix != first.Prefix || st.Renewals != 1 {
			t.Errorf("state after a failed renewal = %+v, want the lease kept", st)
		}

		other := *leaseA
		other.Addr, other.Gateway, other.DNS = netip.MustParseAddr("10.1.2.4"), netip.MustParseAddr("10.1.2.2"), nil
		st = send(netstack.LeaseRenewed, other)
		if st.Prefix != netip.MustParsePrefix("10.1.2.4/24") || st.Gateway != other.Gateway || st.DNS != nil {
			t.Errorf("state after a renewal with another address = %+v", st)
		}
		if st.Failed || st.Renewals != 2 || !st.Since.Equal(time.Now()) {
			t.Errorf("state after a renewal with another address = %+v, want it new since now", st)
		}

		silentNow.Store(true)
		st = send(netstack.LeaseLost, other)
		if st.Source != SourceNone || st.Prefix.IsValid() || st.Renewals != 0 {
			t.Errorf("state after the lease was lost = %+v, want none", st)
		}
		time.Sleep(25 * time.Second)
		if got := a.State().Source; got != SourceNone {
			t.Errorf("source 25 s after the loss = %s, want none", got)
		}
		time.Sleep(15 * time.Second)
		if got := a.State().Source; got != SourceStatic {
			t.Errorf("source 40 s after the loss = %s, want the static address", got)
		}
		silentNow.Store(false)
		time.Sleep(10 * time.Second)
		if st := a.State(); st.Source != SourceDHCP || st.Prefix != first.Prefix {
			t.Errorf("state once the server is back = %+v, want a lease", st)
		}

		silentNow.Store(true)
		send(netstack.LeaseLost, *leaseA)
		time.Sleep(40 * time.Second)
		if got := a.State().Source; got != SourceStatic {
			t.Errorf("source 40 s after the second loss = %s, want the static address again", got)
		}
	})
}

func TestAddresserServesALinkOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := addrConfig()
		stack, l := newFakeStack(cfg, silent), NewLinker(cfg, nil, nil)
		stack.ends = true
		_, stop := runAddresser(t, cfg, stack, l)
		defer stop()

		setLinkUp(l)
		synctest.Wait()
		// A change that is not a new link.
		l.update(func(st *LinkState) { st.Changes++ })
		synctest.Wait()
		if got := stack.attemptCount(); got != 1 {
			t.Fatalf("DHCP started %d times for one link, want once", got)
		}
		setLinkUp(l)
		synctest.Wait()
		if got := stack.attemptCount(); got != 2 {
			t.Errorf("DHCP started %d times for two links, want twice", got)
		}
	})
}

func TestAddresserLeaseEndsWithTheLinkDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := addrConfig()
		stack, l := newFakeStack(cfg, always), NewLinker(cfg, nil, nil)
		a, stop := runAddresser(t, cfg, stack, l)
		defer stop()

		setLinkUp(l)
		synctest.Wait()
		setLinkDown(l)
		time.Sleep(9 * time.Minute)
		if st := a.State(); st.Source != SourceDHCP || stack.attemptCount() != 1 {
			t.Errorf("state = %+v after %d attempts, want the lease kept and no attempt", st, stack.attemptCount())
		}
		time.Sleep(2 * time.Minute)
		if st := a.State(); st.Source != SourceNone || !slices.Equal(stack.calls(), []netip.Prefix{{}}) {
			t.Errorf("state after the lease ended = %+v, addresses set %v, want none", st, stack.calls())
		}
		setLinkUp(l)
		synctest.Wait()
		if st := a.State(); st.Source != SourceDHCP {
			t.Errorf("state on the new link = %+v, want a new lease", st)
		}
	})
}
