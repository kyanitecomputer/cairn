// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package store

import (
	"log/slog"
	"time"

	"src.kyanite.computer/aspeed-go/hal/spinor"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/flashidle"
)

// MinWatchdog is the time the watchdog must have left when an erase or a
// program starts. It is twice the longest erase, so the chip is idle again when
// the watchdog resets the BMC. Whoever arms the watchdog for less than that
// stops all writes to the store.
const MinWatchdog = 2 * flashidle.MaxErase

// guardPoll is how often a write that is held back looks at the watchdog.
const guardPoll = 50 * time.Millisecond

// The opcodes that keep the chip busy, as the flash driver sends them.
const (
	opPageProgram = 0x12
	opSectorErase = 0x21
	opBlockErase  = 0xdc
)

// guard is the bus of a chip that starts no erase and no program shortly before
// the watchdog expires. That happens to a BMC that still runs, but whose
// supervisor stands still: nothing feeds the watchdog then, while the services
// go on writing.
type guard struct {
	spinor.Bus
	left     func() time.Duration
	sleep    func(time.Duration)
	checksum func(off int64, n int) (uint32, error)

	// turn holds a token from the look at the watchdog until the command is
	// out, and during a checksum, which keeps the controller for a while.
	turn chan struct{}
}

// Command implements [spinor.Bus]. It holds an erase or a program back until
// the watchdog has [MinWatchdog] left: for good, if nothing feeds it again.
func (g *guard) Command(tx, rx []byte) error {
	if len(tx) == 0 || (tx[0] != opPageProgram && tx[0] != opSectorErase && tx[0] != opBlockErase) {
		return g.Bus.Command(tx, rx)
	}
	for held := false; ; held = true {
		if done, err := g.try(tx, rx); done {
			return err
		}
		if !held {
			slog.Warn("store: write held back, the watchdog is about to expire", "left", g.left())
		}
		g.sleep(guardPoll)
	}
}

func (g *guard) try(tx, rx []byte) (done bool, err error) {
	g.turn <- struct{}{}
	defer func() { <-g.turn }()
	if g.left() < MinWatchdog {
		return false, nil
	}
	return true, g.Bus.Command(tx, rx)
}

func (g *guard) sum(off int64, n int) (uint32, error) {
	g.turn <- struct{}{}
	defer func() { <-g.turn }()
	return g.checksum(off, n)
}
