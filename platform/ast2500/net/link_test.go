// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/aspeed-go/hal/rtl8211e"
)

// fakePHY answers Status from a script, one entry per call; the last entry
// repeats.
type fakePHY struct {
	mu        sync.Mutex
	script    []phyAnswer
	calls     int
	resetErr  error
	resets    int
	anStarted int
}

type phyAnswer struct {
	status rtl8211e.Status
	err    error
}

func up(speed int, full bool) phyAnswer {
	return phyAnswer{status: rtl8211e.Status{Up: true, Link: Link{SpeedMbps: speed, FullDuplex: full}}}
}

var down = phyAnswer{}

func (p *fakePHY) Reset() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resets++
	return p.resetErr
}

func (p *fakePHY) StartAutoNegotiation() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.anStarted++
	return nil
}

func (p *fakePHY) Status() (rtl8211e.Status, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := min(p.calls, len(p.script)-1)
	p.calls++
	return p.script[i].status, p.script[i].err
}

// fakeMAC records what the link service told it.
type fakeMAC struct {
	mu     sync.Mutex
	events []string
	err    error
}

func (m *fakeMAC) SetLink(l Link) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.events = append(m.events, linkName(l))
	return nil
}

func (m *fakeMAC) LinkDown() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := len(m.events); n == 0 || m.events[n-1] != "down" {
		m.events = append(m.events, "down")
	}
}

func (m *fakeMAC) log() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.events)
}

func linkName(l Link) string {
	if l.SpeedMbps == 0 {
		return "down"
	}
	name := map[int]string{10: "10", 100: "100", 1000: "1000"}[l.SpeedMbps]
	if l.FullDuplex {
		return name + "f"
	}
	return name + "h"
}

func testConfig() Config {
	cfg := DefaultConfig()
	cfg.Poll = time.Second
	cfg.RetryMin = time.Second
	cfg.RetryMax = 8 * time.Second
	return cfg
}

func foundAt(addr uint8, phy PHY) Finder {
	return func() (PHY, PHYInfo, error) {
		return phy, PHYInfo{Addr: addr, ID: rtl8211e.PHYID}, nil
	}
}

func TestLinkerFollowsTheLink(t *testing.T) {
	tests := []struct {
		name   string
		script []phyAnswer
		want   []string
		ups    uint64
	}{
		{"no cable", []phyAnswer{down}, []string{"down"}, 0},
		{"gigabit", []phyAnswer{down, up(1000, true)}, []string{"down", "1000f"}, 1},
		{"lost and regained", []phyAnswer{up(1000, true), down, down, up(1000, true)}, []string{"1000f", "down", "1000f"}, 2},
		{"renegotiated slower", []phyAnswer{up(1000, true), up(100, true)}, []string{"1000f", "100f"}, 1},
		{"half duplex", []phyAnswer{up(10, false)}, []string{"10h"}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				phy := &fakePHY{script: tt.script}
				mac := &fakeMAC{}
				l := NewLinker(testConfig(), foundAt(0, phy), mac)
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error)
				go func() { done <- l.Run(ctx) }()

				time.Sleep(time.Duration(len(tt.script)+2) * time.Second)
				got := slices.Compact(mac.log())
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatalf("Run = %v", err)
				}

				if !slices.Equal(got, tt.want) {
					t.Errorf("MAC saw %v, want %v", got, tt.want)
				}
				if phy.resets != 1 || phy.anStarted != 1 {
					t.Errorf("reset %d times, negotiation started %d times; want once each", phy.resets, phy.anStarted)
				}
				st := l.State()
				if st.UpCount != tt.ups {
					t.Errorf("UpCount = %d, want %d", st.UpCount, tt.ups)
				}
			})
		})
	}
}

func TestLinkerStateWhileUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		phy := &fakePHY{script: []phyAnswer{up(100, true)}}
		l := NewLinker(testConfig(), foundAt(7, phy), &fakeMAC{})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() { done <- l.Run(ctx) }()

		time.Sleep(1500 * time.Millisecond)
		st := l.State()
		if !st.Up || st.Link != (Link{SpeedMbps: 100, FullDuplex: true}) {
			t.Errorf("state = %+v, want 100 full up", st)
		}
		if !st.PHYFound || st.PHY.Addr != 7 {
			t.Errorf("PHY = %+v found %v, want address 7", st.PHY, st.PHYFound)
		}
		select {
		case <-l.Changes():
		default:
			t.Error("no change was signalled")
		}
		cancel()
		<-done
		if l.State().Up {
			t.Error("link still up after the service ended")
		}
	})
}

func TestLinkerRetriesWithGrowingPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var at []time.Duration
		start := time.Now()
		find := func() (PHY, PHYInfo, error) {
			mu.Lock()
			defer mu.Unlock()
			at = append(at, time.Since(start))
			return nil, PHYInfo{}, errors.New("no PHY answers on the MDIO bus")
		}
		mac := &fakeMAC{}
		l := NewLinker(testConfig(), find, mac)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() { done <- l.Run(ctx) }()

		time.Sleep(40 * time.Second)
		st := l.State()
		cancel()
		<-done

		want := []time.Duration{0, 1, 3, 7, 15, 23, 31, 39}
		for i := range want {
			want[i] *= time.Second
		}
		if !slices.Equal(at, want) {
			t.Errorf("find calls at %v, want %v", at, want)
		}
		if st.PHYFound || st.Up || st.Err == "" {
			t.Errorf("state = %+v, want no PHY, down and an error", st)
		}
	})
}

func TestLinkerFindsPHYLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		phy := &fakePHY{script: []phyAnswer{up(1000, true)}}
		calls := 0
		find := func() (PHY, PHYInfo, error) {
			calls++
			if calls < 3 {
				return nil, PHYInfo{}, errors.New("not yet")
			}
			return phy, PHYInfo{ID: rtl8211e.PHYID}, nil
		}
		l := NewLinker(testConfig(), find, &fakeMAC{})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() { done <- l.Run(ctx) }()

		time.Sleep(10 * time.Second)
		st := l.State()
		cancel()
		<-done
		if !st.Up || st.Err != "" {
			t.Errorf("state = %+v, want up with no error", st)
		}
	})
}

func TestLinkerRecoversFromPHYFailure(t *testing.T) {
	tests := []struct {
		name string
		phy  func() *fakePHY
	}{
		{"status error", func() *fakePHY {
			return &fakePHY{script: []phyAnswer{up(1000, true), {err: errors.New("mdio: timeout")}, up(1000, true)}}
		}},
		{"reset error", func() *fakePHY {
			return &fakePHY{script: []phyAnswer{up(1000, true)}, resetErr: errors.New("reset timeout")}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				phy := tt.phy()
				finds := 0
				find := func() (PHY, PHYInfo, error) {
					finds++
					return phy, PHYInfo{}, nil
				}
				l := NewLinker(testConfig(), find, &fakeMAC{})
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error)
				go func() { done <- l.Run(ctx) }()
				time.Sleep(10 * time.Second)
				cancel()
				<-done
				if finds < 2 {
					t.Errorf("PHY looked for %d times, want a retry", finds)
				}
			})
		})
	}
}

func TestLinkerRetriesAMACThatDoesNotStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		phy := &fakePHY{script: []phyAnswer{up(1000, true)}}
		mac := &fakeMAC{err: errors.New("reset timeout")}
		l := NewLinker(testConfig(), foundAt(0, phy), mac)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() { done <- l.Run(ctx) }()

		time.Sleep(3500 * time.Millisecond)
		if st := l.State(); st.Up || st.Err == "" {
			t.Errorf("state = %+v, want down with an error", st)
		}
		mac.mu.Lock()
		mac.err = nil
		mac.mu.Unlock()
		time.Sleep(2 * time.Second)
		if st := l.State(); !st.Up || st.Err != "" {
			t.Errorf("state = %+v, want up once the MAC starts", st)
		}
		cancel()
		<-done
	})
}
