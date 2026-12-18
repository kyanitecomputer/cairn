// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/core/netstack"
)

// fakeStack answers DHCP attempts from a function of the attempt number.
type fakeStack struct {
	mu        sync.Mutex
	attempts  int
	staticErr error
	statics   []netip.Prefix
	releases  int
	// releasedBefore records the DHCP attempt number each release preceded.
	releasedBefore []int
	// answer returns the lease of attempt n (from 1), or an error. A nil
	// lease and error means the server stayed silent until the attempt ended.
	answer func(n int) (*netstack.Lease, error)
}

func (s *fakeStack) DHCP(ctx context.Context) (Lease, error) {
	s.mu.Lock()
	s.attempts++
	n := s.attempts
	s.mu.Unlock()
	lease, err := s.answer(n)
	if lease != nil {
		return Lease{Lease: *lease, DNS: dnsServers}, nil
	}
	if err != nil {
		return Lease{}, err
	}
	<-ctx.Done()
	return Lease{}, ctx.Err()
}

func (s *fakeStack) SetStatic(p netip.Prefix) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.staticErr != nil {
		return s.staticErr
	}
	s.statics = append(s.statics, p)
	return nil
}

func (s *fakeStack) Release() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releases++
	s.releasedBefore = append(s.releasedBefore, s.attempts+1)
	return nil
}

func (s *fakeStack) attemptCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attempts
}

var (
	leaseA = &netstack.Lease{
		Addr: netip.MustParseAddr("10.1.2.3"), Gateway: netip.MustParseAddr("10.1.2.1"), SubnetBits: 24,
	}
	staticPrefix = netip.MustParsePrefix("192.168.0.2/24")
	dnsServers   = []netip.Addr{netip.MustParseAddr("10.1.2.53")}
)

func silent(int) (*netstack.Lease, error) { return nil, nil }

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

// runAddresser starts the service and returns it with a function that stops it.
func runAddresser(t *testing.T, cfg Config, stack Stack) (*Addresser, *Linker, func()) {
	t.Helper()
	l := NewLinker(cfg, nil, nil)
	a := NewAddresser(cfg, stack, l)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- a.Run(ctx) }()
	return a, l, func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
	}
}

func TestAddresserWaitsForTheLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stack := &fakeStack{answer: func(int) (*netstack.Lease, error) { return leaseA, nil }}
		a, l, stop := runAddresser(t, addrConfig(), stack)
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
		if len(stack.statics) != 0 {
			t.Errorf("static address applied with a lease: %v", stack.statics)
		}
	})
}

func TestAddresserFallsBackToStaticAndKeepsAsking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The server answers on the 12th attempt, long after the fallback.
		stack := &fakeStack{answer: func(n int) (*netstack.Lease, error) {
			if n >= 12 {
				return leaseA, nil
			}
			return nil, nil
		}}
		a, l, stop := runAddresser(t, addrConfig(), stack)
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
		if st := a.State(); st.Source != SourceDHCP {
			t.Errorf("state after the server answered = %+v, want DHCP", st)
		}
		if len(stack.statics) != 1 {
			t.Errorf("static address applied %d times, want once", len(stack.statics))
		}
	})
}

func TestAddresserWithoutStaticOnlyWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := addrConfig()
		cfg.Static = netip.Prefix{}
		stack := &fakeStack{answer: silent}
		a, l, stop := runAddresser(t, cfg, stack)
		defer stop()

		setLinkUp(l)
		time.Sleep(10 * time.Minute)
		if a.State().Source != SourceNone || len(stack.statics) != 0 {
			t.Errorf("state = %+v, statics %v; want nothing applied", a.State(), stack.statics)
		}
		if stack.attemptCount() < 10 {
			t.Errorf("%d DHCP attempts in 10 minutes, want it to keep trying", stack.attemptCount())
		}
	})
}

func TestAddresserStaticFailureIsNotFinal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stack := &fakeStack{answer: silent, staticErr: errors.New("no such stack")}
		a, l, stop := runAddresser(t, addrConfig(), stack)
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
		stack := &fakeStack{answer: silent}
		a, l, stop := runAddresser(t, addrConfig(), stack)
		defer stop()

		setLinkUp(l)
		time.Sleep(20 * time.Second)
		setLinkDown(l)
		time.Sleep(10 * time.Second)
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
	synctest.Test(t, func(t *testing.T) {
		leases := []*netstack.Lease{
			leaseA,
			{Addr: netip.MustParseAddr("172.16.0.9"), SubnetBits: 16},
		}
		stack := &fakeStack{answer: func(n int) (*netstack.Lease, error) { return leases[n-1], nil }}
		a, l, stop := runAddresser(t, addrConfig(), stack)
		defer stop()

		setLinkUp(l)
		synctest.Wait()
		if got := a.State().Prefix; got != netip.MustParsePrefix("10.1.2.3/24") {
			t.Fatalf("first lease = %s", got)
		}
		setLinkDown(l)
		synctest.Wait()
		if got := a.State().Prefix; got != netip.MustParsePrefix("10.1.2.3/24") {
			t.Errorf("address after the link dropped = %s, want it kept", got)
		}
		setLinkUp(l)
		synctest.Wait()
		if got := a.State().Prefix; got != netip.MustParsePrefix("172.16.0.9/16") {
			t.Errorf("address on the new link = %s, want the new lease", got)
		}
		// The first link had nothing to release; the second released the
		// first link's address before its own DHCP attempt (attempt 2).
		if !slices.Equal(stack.releasedBefore, []int{2}) {
			t.Errorf("releases before attempts %v, want [2]", stack.releasedBefore)
		}
	})
}
