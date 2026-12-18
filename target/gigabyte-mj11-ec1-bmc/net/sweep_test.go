// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"src.kyanite.computer/aspeed-go/hal/ast2500net"
	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
)

// fakeBoard is a MAC and a PHY whose receive timing works for RX delays in
// [goodFrom, goodTo]; elsewhere every frame arrives flagged bad.
type fakeBoard struct {
	delay              ast2500net.Delay
	history            []ast2500net.Delay
	goodFrom, goodTo   uint8
	applyErr           func(d ast2500net.Delay, call int) error
	applies            int
	linkUpAfterApplies int // link reads down after this many applies; 0 never

	stats   ftgmac100.Stats
	sent    uint64
	replies uint64
	probes  int
}

func (b *fakeBoard) Delays() (ast2500net.Delay, error) { return b.delay, nil }

func (b *fakeBoard) Apply(d ast2500net.Delay) error {
	b.applies++
	if b.applyErr != nil {
		if err := b.applyErr(d, b.applies); err != nil {
			return err
		}
	}
	b.delay = d
	b.history = append(b.history, d)
	return nil
}

func (b *fakeBoard) Stats() ftgmac100.Stats { return b.stats }

func (b *fakeBoard) Probe() error {
	b.probes++
	b.sent++
	good := b.delay.RX >= b.goodFrom && b.delay.RX <= b.goodTo
	if good {
		b.stats.RxFrames += 3
		b.replies++
	} else {
		b.stats.RxErrors += 3
		b.stats.RxCRC += 2
		b.stats.RxRXErr++
	}
	return nil
}

func (b *fakeBoard) Counts() (uint64, uint64) { return b.sent, b.replies }

func (b *fakeBoard) LinkUp() bool {
	return b.linkUpAfterApplies == 0 || b.applies < b.linkUpAfterApplies
}

func newBoard() *fakeBoard {
	return &fakeBoard{delay: ast2500net.Delay{TX: 8, RX: 2}, goodFrom: 1, goodTo: 20}
}

func never() bool { return false }

func TestSweepRXFindsTheWindowAndRestores(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard()
		var emitted []SweepRow
		rows, err := RunSweep(SweepConfig{Which: SweepRX, From: 0, To: 63, Step: 8}, b, b, never, func(r SweepRow) { emitted = append(emitted, r) })
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(rows, emitted) {
			t.Error("emit and the result differ")
		}
		var values []uint8
		for _, r := range rows {
			values = append(values, r.Value)
		}
		if !slices.Equal(values, []uint8{0, 8, 16, 24, 32, 40, 48, 56}) {
			t.Fatalf("values = %v", values)
		}
		for _, r := range rows {
			good := r.Value >= 1 && r.Value <= 20
			if good && (r.Delta.RxErrors != 0 || r.Delta.RxFrames == 0 || r.Replies != r.Sent) {
				t.Errorf("value %d: %+v, want clean traffic", r.Value, r)
			}
			if !good && (r.Delta.RxErrors == 0 || r.Delta.RxCRC == 0 || r.Replies != 0) {
				t.Errorf("value %d: %+v, want errors counted by reason", r.Value, r)
			}
			if r.Sent == 0 {
				t.Errorf("value %d: no probes sent", r.Value)
			}
		}
		if b.delay != (ast2500net.Delay{TX: 8, RX: 2}) {
			t.Errorf("delay left at %+v, want the original", b.delay)
		}
		for _, d := range b.history[:len(b.history)-1] {
			if d.TX != 8 {
				t.Errorf("an RX sweep changed TX: %+v", d)
			}
		}
	})
}

func TestSweepTXChangesOnlyTX(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard()
		if _, err := RunSweep(SweepConfig{Which: SweepTX, From: 0, To: 31, Step: 16}, b, b, never, func(SweepRow) {}); err != nil {
			t.Fatal(err)
		}
		for _, d := range b.history {
			if d.RX != 2 {
				t.Errorf("a TX sweep changed RX: %+v", d)
			}
		}
		if b.delay != (ast2500net.Delay{TX: 8, RX: 2}) {
			t.Errorf("delay left at %+v", b.delay)
		}
	})
}

func TestSweepAbortRestores(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard()
		polls := 0
		abort := func() bool { polls++; return polls > 25 }
		rows, err := RunSweep(SweepConfig{Which: SweepRX, From: 0, To: 63, Step: 4}, b, b, abort, func(SweepRow) {})
		if !errors.Is(err, ErrSweepAborted) {
			t.Fatalf("err = %v, want an abort", err)
		}
		if len(rows) == 0 || len(rows) >= 16 {
			t.Errorf("%d rows, want a partial sweep", len(rows))
		}
		if b.delay != (ast2500net.Delay{TX: 8, RX: 2}) {
			t.Errorf("delay left at %+v after the abort", b.delay)
		}
	})
}

func TestSweepErrorRestores(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard()
		boom := errors.New("scu locked")
		b.applyErr = func(d ast2500net.Delay, call int) error {
			if call == 3 {
				return boom
			}
			return nil
		}
		rows, err := RunSweep(SweepConfig{Which: SweepRX, From: 0, To: 63, Step: 8}, b, b, never, func(SweepRow) {})
		if !errors.Is(err, boom) || errors.Is(err, ErrSweepRestore) {
			t.Fatalf("err = %v, want the apply error alone", err)
		}
		if len(rows) != 3 || !errors.Is(rows[2].Err, boom) {
			t.Errorf("rows = %+v", rows)
		}
		if b.delay != (ast2500net.Delay{TX: 8, RX: 2}) {
			t.Errorf("delay left at %+v", b.delay)
		}
	})
}

func TestSweepReportsAFailedRestore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard()
		b.applyErr = func(d ast2500net.Delay, call int) error {
			if d == (ast2500net.Delay{TX: 8, RX: 2}) {
				return errors.New("MAC will not start")
			}
			return nil
		}
		_, err := RunSweep(SweepConfig{Which: SweepRX, From: 8, To: 16, Step: 8}, b, b, never, func(SweepRow) {})
		if !errors.Is(err, ErrSweepRestore) {
			t.Fatalf("err = %v, want ErrSweepRestore", err)
		}
		if !strings.Contains(err.Error(), "LINK MAY BE BROKEN") {
			t.Errorf("error text %q is not loud", err)
		}
		if b.applies < 4 {
			t.Errorf("restore tried %d times in total, want a retry", b.applies)
		}
	})
}

func TestSweepStopsWhenTheLinkDrops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard()
		b.linkUpAfterApplies = 3
		rows, err := RunSweep(SweepConfig{Which: SweepRX, From: 0, To: 63, Step: 4}, b, b, never, func(SweepRow) {})
		if err == nil || !strings.Contains(err.Error(), "link went down") {
			t.Fatalf("err = %v", err)
		}
		if len(rows) != 3 {
			t.Errorf("%d rows before the stop", len(rows))
		}
		if b.delay != (ast2500net.Delay{TX: 8, RX: 2}) {
			t.Errorf("delay left at %+v", b.delay)
		}
	})
}

func TestSweepConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  SweepConfig
		ok   bool
	}{
		{"rx", SweepConfig{Which: SweepRX, To: 63}, true},
		{"tx", SweepConfig{Which: SweepTX, From: 4, To: 8}, true},
		{"other", SweepConfig{Which: "both", To: 8}, false},
		{"empty", SweepConfig{To: 8}, false},
		{"backwards", SweepConfig{Which: SweepRX, From: 9, To: 8}, false},
		{"too wide", SweepConfig{Which: SweepRX, To: 64}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Normalize()
			if (err == nil) != tt.ok {
				t.Fatalf("Normalize = %v, ok want %v", err, tt.ok)
			}
			if tt.ok && (tt.cfg.Step != DefaultSweepStep || tt.cfg.Window != DefaultSweepWindow) {
				t.Errorf("defaults not filled: %+v", tt.cfg)
			}
		})
	}
}

func TestSweepRowFormat(t *testing.T) {
	row := SweepRow{
		Value: 34, Sent: 15, Replies: 14,
		Delta: ftgmac100.Stats{RxFrames: 40, RxErrors: 6, RxCRC: 4, RxRXErr: 1, RxRunt: 1},
	}
	got := FormatSweepRow(row)
	for _, want := range []string{"34", "(1,2)", "40", "15", "14"} {
		if !strings.Contains(got, want) {
			t.Errorf("row %q lacks %q", got, want)
		}
	}
	if h := FormatSweepHeader("rx"); len(strings.Fields(h)) < 12 {
		t.Errorf("header %q", h)
	}
	if got := FormatSweepRow(SweepRow{Value: 5, Err: errors.New("boom")}); !strings.Contains(got, "error: boom") {
		t.Errorf("row %q", got)
	}
}
