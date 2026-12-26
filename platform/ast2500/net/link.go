// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"src.kyanite.computer/aspeed-go/hal/rtl8211e"
)

// Link is a negotiated link mode.
type Link = rtl8211e.Link

// PHY is the part of the PHY driver that the link service uses.
type PHY interface {
	Reset() error
	StartAutoNegotiation() error
	Status() (rtl8211e.Status, error)
}

// PHYInfo says where a PHY was found.
type PHYInfo struct {
	Addr uint8
	ID   uint32
}

// Finder locates the PHY, for example by a scan of the MDIO bus.
type Finder func() (PHY, PHYInfo, error)

// MAC is what the link service tells the MAC about the link.
type MAC interface {
	// SetLink starts the MAC in the given mode, restarting it if it ran.
	SetLink(Link) error
	// LinkDown stops the MAC from moving frames.
	LinkDown()
}

// LinkState is a snapshot of the link service.
type LinkState struct {
	// PHYFound is set while a PHY answers; PHY says where.
	PHYFound bool
	PHY      PHYInfo

	// Up is set when the link is up and the MAC runs in Link's mode.
	Up   bool
	Link Link

	// Since is when Up last changed, and Changes counts the changes. UpCount
	// counts the transitions to up, so a waiter can tell a new link from the
	// one it knows.
	Since   time.Time
	Changes uint64
	UpCount uint64

	// Err is the last problem the service met, until the next success.
	Err string
}

// Linker finds the PHY, negotiates the link and follows it.
type Linker struct {
	cfg  Config
	find Finder
	mac  MAC

	mu      sync.Mutex
	st      LinkState
	changed chan struct{}
	lastErr string
}

// NewLinker returns a link service. cfg must be normalized.
func NewLinker(cfg Config, find Finder, mac MAC) *Linker {
	return &Linker{cfg: cfg, find: find, mac: mac, changed: make(chan struct{}, 1)}
}

// State returns a snapshot of the service.
func (l *Linker) State() LinkState {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.st
}

// Changes returns a channel that receives after every change of the state,
// coalesced: a receiver reads State to see where things are.
func (l *Linker) Changes() <-chan struct{} {
	return l.changed
}

// Run serves the link until ctx ends. A PHY that is missing or stops
// answering is looked for again after a pause that grows to RetryMax; a link
// that is down is not a failure.
func (l *Linker) Run(ctx context.Context) error {
	pause := l.cfg.RetryMin
	for ctx.Err() == nil {
		err := l.session(ctx)
		if ctx.Err() != nil {
			break
		}
		l.fail(err)
		l.update(func(st *LinkState) { st.PHYFound = false })
		l.setDown()
		if err := sleep(ctx, pause); err != nil {
			break
		}
		pause = min(pause*2, l.cfg.RetryMax)
	}
	l.setDown()
	return ctx.Err()
}

// session drives one PHY until it fails, and returns why.
func (l *Linker) session(ctx context.Context) error {
	phy, info, err := l.find()
	if err != nil {
		return fmt.Errorf("find phy: %w", err)
	}
	l.update(func(st *LinkState) { st.PHYFound, st.PHY = true, info })
	if err := phy.Reset(); err != nil {
		return fmt.Errorf("reset phy: %w", err)
	}
	if err := phy.StartAutoNegotiation(); err != nil {
		return fmt.Errorf("start auto-negotiation: %w", err)
	}
	slog.Info("phy found, negotiating", "addr", info.Addr, "id", fmt.Sprintf("%08x", info.ID))

	var applied Link
	tick := time.NewTicker(l.cfg.Poll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		status, err := phy.Status()
		if err != nil {
			return fmt.Errorf("read phy status: %w", err)
		}
		switch {
		case !status.Up:
			applied = Link{}
			l.setDown()
		case status.Link != applied || !l.State().Up:
			if err := l.mac.SetLink(status.Link); err != nil {
				l.fail(fmt.Errorf("start mac: %w", err))
				continue
			}
			applied = status.Link
			l.setUp(status.Link)
		}
	}
}

func (l *Linker) setUp(link Link) {
	slog.Info("link up", "speed_mbps", link.SpeedMbps, "full_duplex", link.FullDuplex)
	l.update(func(st *LinkState) {
		if !st.Up {
			st.Changes++
			st.UpCount++
			st.Since = time.Now()
		}
		st.Up, st.Link, st.Err = true, link, ""
	})
	l.mu.Lock()
	l.lastErr = ""
	l.mu.Unlock()
}

func (l *Linker) setDown() {
	l.mac.LinkDown()
	l.update(func(st *LinkState) {
		if st.Up {
			slog.Info("link down")
			st.Changes++
			st.Since = time.Now()
		}
		st.Up, st.Link = false, Link{}
	})
}

// fail records a problem. It is logged when it differs from the last, so that
// a board without a PHY does not fill the log.
func (l *Linker) fail(err error) {
	msg := err.Error()
	l.mu.Lock()
	repeat := msg == l.lastErr
	l.lastErr = msg
	l.mu.Unlock()
	if !repeat {
		slog.Warn("link: " + msg)
	}
	l.update(func(st *LinkState) { st.Err = msg })
}

// note records a problem, or with nil that the last one is over.
func (l *Linker) note(err error) {
	if err != nil {
		l.fail(err)
		return
	}
	l.mu.Lock()
	l.lastErr = ""
	l.mu.Unlock()
	l.update(func(st *LinkState) { st.Err = "" })
}

func (l *Linker) update(f func(*LinkState)) {
	l.mu.Lock()
	before := l.st
	f(&l.st)
	changed := l.st != before
	l.mu.Unlock()
	if changed {
		select {
		case l.changed <- struct{}{}:
		default:
		}
	}
}

// sleep waits for d or until ctx ends, whichever is first.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
