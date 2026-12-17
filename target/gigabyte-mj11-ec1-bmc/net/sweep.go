// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"errors"
	"fmt"
	"time"

	"src.kyanite.computer/aspeed-go/hal/ast2500net"
	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
)

// Sweep defaults.
const (
	DefaultSweepStep   = 4
	DefaultSweepWindow = 1500 * time.Millisecond

	sweepSettle   = 200 * time.Millisecond
	sweepProbeGap = 100 * time.Millisecond
)

// Sweep errors.
var (
	// ErrSweepAborted is returned when the operator stopped a sweep. The
	// delay was restored.
	ErrSweepAborted = errors.New("net: delay sweep aborted")
	// ErrSweepRestore is returned when the original delay could not be put
	// back, which leaves the link in an unknown state.
	ErrSweepRestore = errors.New("net: LINK MAY BE BROKEN, the original delay was not restored")
)

// Which clock delay a sweep changes.
const (
	SweepRX = "rx"
	SweepTX = "tx"
)

// SweepConfig says what to sweep. Values are the six bit delay fields of
// SCU48: bit 5 inverts the clock, bits 4:0 are the delay line stage, which is
// 0.12 ns typically per step (AST2500 datasheet, Figure 47).
type SweepConfig struct {
	// Which is [SweepRX] or [SweepTX].
	Which string
	// From, To and Step are the values to try, From to To inclusive.
	From, To, Step uint8
	// Window is how long traffic is counted for each value. Default 1.5 s.
	Window time.Duration
}

// Normalize fills defaults and checks the range.
func (c *SweepConfig) Normalize() error {
	if c.Which != SweepRX && c.Which != SweepTX {
		return fmt.Errorf("net: sweep %q: want rx or tx", c.Which)
	}
	if c.Step == 0 {
		c.Step = DefaultSweepStep
	}
	if c.Window <= 0 {
		c.Window = DefaultSweepWindow
	}
	if c.To > ast2500net.MaxDelay || c.From > c.To {
		return fmt.Errorf("net: sweep range %d..%d is not within 0..%d", c.From, c.To, ast2500net.MaxDelay)
	}
	return nil
}

// Tuner changes the clock delay of the MAC.
type Tuner interface {
	// Delays returns the delays now in effect.
	Delays() (ast2500net.Delay, error)
	// Apply sets the delays, which restarts the MAC in the mode of the link.
	Apply(ast2500net.Delay) error
}

// Prober generates traffic and counts what came back.
type Prober interface {
	// Stats returns the MAC's frame counters.
	Stats() ftgmac100.Stats
	// Probe sends one ARP request to the gateway.
	Probe() error
	// Counts returns the requests sent so far and the replies from the
	// gateway seen.
	Counts() (sent, replies uint64)
	// Link says the link is still up.
	LinkUp() bool
}

// SweepRow is the outcome for one delay value.
type SweepRow struct {
	Value uint8
	Delta ftgmac100.Stats
	// Sent counts the ARP requests, Replies the answers to them.
	Sent, Replies uint64
	// Err is set when the value could not be applied.
	Err error
}

// RunSweep tries each delay value in turn, counts the frames of a time window
// with it, and restores the original delay at the end, whatever happens: an
// error, an abort or a delay that no longer receives anything. emit gets each
// row when it is done. abort is polled between probes.
//
// The delay of the other direction stays as it is.
func RunSweep(cfg SweepConfig, t Tuner, p Prober, abort func() bool, emit func(SweepRow)) (rows []SweepRow, err error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	orig, err := t.Delays()
	if err != nil {
		return nil, err
	}
	defer func() {
		if rerr := restore(t, orig); rerr != nil {
			err = errors.Join(err, rerr)
		}
	}()

	for v := int(cfg.From); v <= int(cfg.To); v += int(cfg.Step) {
		if abort() {
			return rows, ErrSweepAborted
		}
		row, aborted := sweepOne(cfg, uint8(v), orig, t, p, abort)
		rows = append(rows, row)
		emit(row)
		if row.Err != nil {
			return rows, row.Err
		}
		if aborted {
			return rows, ErrSweepAborted
		}
		if !p.LinkUp() {
			return rows, errors.New("net: link went down during the sweep")
		}
	}
	return rows, nil
}

func sweepOne(cfg SweepConfig, v uint8, orig ast2500net.Delay, t Tuner, p Prober, abort func() bool) (row SweepRow, aborted bool) {
	row.Value = v
	d := orig
	if cfg.Which == SweepRX {
		d.RX = v
	} else {
		d.TX = v
	}
	if row.Err = t.Apply(d); row.Err != nil {
		return row, false
	}
	time.Sleep(sweepSettle)

	before := p.Stats()
	sent0, rep0 := p.Counts()
	for waited := time.Duration(0); waited < cfg.Window; waited += sweepProbeGap {
		if abort() {
			aborted = true
			break
		}
		if row.Err = p.Probe(); row.Err != nil {
			return row, false
		}
		time.Sleep(sweepProbeGap)
	}
	row.Delta = p.Stats().Sub(before)
	sent1, rep1 := p.Counts()
	row.Sent, row.Replies = sent1-sent0, rep1-rep0
	return row, aborted
}

// restore puts the delay back and checks it by reading it, trying twice.
func restore(t Tuner, orig ast2500net.Delay) error {
	var err error
	for range 2 {
		if err = t.Apply(orig); err == nil {
			var got ast2500net.Delay
			if got, err = t.Delays(); err == nil && got == orig {
				return nil
			}
			if err == nil {
				err = fmt.Errorf("read back %+v", got)
			}
		}
		time.Sleep(sweepSettle)
	}
	return fmt.Errorf("%w: %w", ErrSweepRestore, err)
}

// FormatSweepHeader and FormatSweepRow render the table of a sweep.
func FormatSweepHeader(which string) string {
	return fmt.Sprintf("%-7s %-11s %6s %6s %6s %6s %6s %6s %6s %6s %6s %6s",
		which, "(inv,stage)", "rx ok", "bad", "crc", "rxerr", "long", "runt", "odd", "fifo", "arp tx", "arp rx")
}

// FormatSweepRow renders one row, see [FormatSweepHeader].
func FormatSweepRow(r SweepRow) string {
	inv := 0
	if r.Value&0x20 != 0 {
		inv = 1
	}
	pos := fmt.Sprintf("(%d,%d)", inv, r.Value&0x1f)
	if r.Err != nil {
		return fmt.Sprintf("%-7d %-11s error: %v", r.Value, pos, r.Err)
	}
	d := r.Delta
	return fmt.Sprintf("%-7d %-11s %6d %6d %6d %6d %6d %6d %6d %6d %6d %6d",
		r.Value, pos, d.RxFrames, d.RxErrors, d.RxCRC, d.RxRXErr, d.RxTooLong, d.RxRunt, d.RxOddNibble, d.RxFIFOFull, r.Sent, r.Replies)
}

// SweepNote explains the table of a sweep.
const SweepNote = "rx ok and bad count the frames the MAC received in the window, arp tx the requests sent to the gateway and arp rx\n" +
	"its answers. A good value has many ok, no bad and every request answered."
