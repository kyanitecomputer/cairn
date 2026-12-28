// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package flashidle

import (
	"testing"
	"time"

	"src.kyanite.computer/aspeed-go/hal/spi"
	"src.kyanite.computer/aspeed-go/hal/spinor/spinortest"
)

const (
	block  = 64 << 10
	base   = spi.AST2500FMCBase
	window = spi.AST2500FMCWindow
)

// board is the controller with the chip and the watchdog. Each access takes a
// microsecond.
type board struct {
	t      *testing.T
	now    time.Time
	regs   map[uint32]uint32
	chip   *spinortest.Chip
	tx     []byte
	enable bool // 0x66 came last
	locked bool // FMC00 takes no write enable
	stuck  bool // the status always reads busy
	resets int
	// filters is Flash.Filters.
	filters bool

	armed    time.Time
	timeout  time.Duration
	starts   int
	accesses int
}

func newBoard(t *testing.T, erase time.Duration) *board {
	b := &board{t: t, now: time.Unix(0, 0), filters: true, regs: map[uint32]uint32{ceType: 0x8000_002a}}
	cfg := spinortest.MicronMT25QL512()
	cfg.EraseTime64K = erase
	cfg.Now = func() time.Time { return b.now }
	b.chip = spinortest.New(cfg, make([]byte, 4*block))
	return b
}

func (b *board) flash() *Flash {
	return &Flash{Base: base, Window: window, Filters: b.filters, Registers: b, Memory: b, Watchdog: b}
}

func (b *board) step() {
	b.accesses++
	b.now = b.now.Add(time.Microsecond)
	if b.starts > 0 && b.now.Sub(b.armed) >= b.timeout {
		b.t.Fatal("the watchdog expired during the wait")
	}
}

func (b *board) Read(addr uint32) uint32 { b.step(); return b.regs[addr-base] }

func (b *board) Write(addr, val uint32) {
	b.step()
	addr -= base
	if addr == ceType && b.locked {
		return
	}
	selected := b.selected()
	b.regs[addr] = val
	if selected && !b.selected() {
		b.command()
	}
}

func (b *board) selected() bool {
	return b.regs[ce0Control]&(userMode|deselect) == userMode && b.regs[ceType]&ce0WriteEnable != 0
}

// command runs what came in while CE# was low.
func (b *board) command() {
	tx := b.tx
	b.tx = nil
	if len(tx) == 0 {
		return
	}
	switch tx[0] {
	case opReadStatus:
		return
	case opResetEnable:
		b.enable = true
		return
	case opReset:
		if b.enable {
			b.resets++
			b.chip.Cut()
			b.chip.PowerOn()
		}
	default:
		if err := b.chip.Command(tx, nil); err != nil {
			b.t.Fatal(err)
		}
	}
	b.enable = false
}

func (b *board) Write8(addr uint32, v uint8) {
	b.step()
	if addr == window && b.selected() {
		b.tx = append(b.tx, v)
	}
}

func (b *board) Read8(uint32) uint8 {
	b.step()
	if !b.selected() || len(b.tx) == 0 {
		return 0
	}
	if b.stuck {
		return 0xff
	}
	var rx [1]byte
	if err := b.chip.Command(b.tx, rx[:]); err != nil {
		b.t.Fatal(err)
	}
	return rx[0]
}

func (b *board) Start(d time.Duration) {
	if b.accesses != 0 {
		b.t.Error("the flash was touched before the watchdog was armed")
	}
	b.starts++
	b.armed, b.timeout = b.now, d
}

func (b *board) Remaining() time.Duration {
	b.now = b.now.Add(time.Microsecond)
	return b.timeout - b.now.Sub(b.armed)
}

// begin sends n bytes of a command the way the driver does, and leaves the
// controller in the middle of it if they are not all.
func (b *board) begin(tx []byte, n int) {
	b.Write(base+ceType, b.regs[ceType]|ce0WriteEnable)
	b.Write(base+ce0Control, userMode)
	for _, v := range tx[:n] {
		b.Write8(window, v)
	}
	if n == len(tx) {
		b.Write(base+ce0Control, userMode|deselect)
	}
	b.accesses = 0
}

func (b *board) idle() bool {
	var st [1]byte
	if err := b.chip.Command([]byte{opReadStatus}, st[:]); err != nil {
		b.t.Fatal(err)
	}
	return st[0]&statusWIP == 0
}

var (
	writeEnable = []byte{0x06}
	erase       = []byte{0xdc, 0, 1, 0, 0}
)

func TestWaitLeavesTheChipIdle(t *testing.T) {
	tests := []struct {
		name     string
		erase    time.Duration // 0: no erase runs
		locked   bool
		stuck    bool
		want     Result
		min, max time.Duration
		resets   int
	}{
		{name: "idle", want: Idle, max: time.Millisecond},
		{name: "typical erase", erase: 150 * time.Millisecond, want: Idle, min: 149 * time.Millisecond, max: 151 * time.Millisecond},
		{name: "longest erase", erase: MaxErase, want: Idle, min: 999 * time.Millisecond, max: 1001 * time.Millisecond},
		{name: "erase that does not end", erase: time.Hour, want: Aborted, min: waitErase, max: waitErase + time.Millisecond, resets: 1},
		{name: "chip that stays busy", stuck: true, want: Busy, min: waitErase + waitReset, max: waitErase + waitReset + time.Millisecond, resets: 1},
		{name: "controller locked", erase: MaxErase, locked: true, want: Unknown, min: waitErase, max: waitErase + time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newBoard(t, tt.erase)
			if tt.erase > 0 {
				b.begin(writeEnable, 1)
				b.begin(erase, len(erase))
				if b.idle() {
					t.Fatal("no erase runs")
				}
			}
			b.stuck = tt.stuck
			if tt.locked {
				b.locked = true
				b.regs[ceType] &^= ce0WriteEnable
			}
			start := b.now
			if got := b.flash().Wait(); got != tt.want {
				t.Errorf("Wait = %v, want %v", got, tt.want)
			}
			if took := b.now.Sub(start); took < tt.min || took > tt.max {
				t.Errorf("took %v, want %v to %v", took, tt.min, tt.max)
			}
			if !b.idle() {
				t.Error("the chip is busy after Wait")
			}
			if b.resets != tt.resets {
				t.Errorf("%d software resets, want %d", b.resets, tt.resets)
			}
			if b.starts != 1 || b.Remaining() < MaxErase-time.Millisecond {
				t.Errorf("watchdog armed %d times, %v left", b.starts, b.Remaining())
			}
			if v := b.chip.Violations(); len(v) != 0 {
				t.Errorf("violations: %v", v)
			}
		})
	}
}

// TestWaitTakesOverAnywhere: the crash may come between any two bytes of a
// command. What the chip makes of the part it got has to be over after Wait.
func TestWaitTakesOverAnywhere(t *testing.T) {
	program := append([]byte{0x12, 0, 0, 1, 0}, make([]byte, 256)...)
	for _, tx := range [][]byte{{opReadStatus}, erase, program} {
		for n := range len(tx) + 1 {
			b := newBoard(t, MaxErase)
			b.begin(writeEnable, 1)
			b.begin(tx, n)
			if got := b.flash().Wait(); got != Idle {
				t.Errorf("%#02x, %d of %d bytes: Wait = %v", tx[0], n, len(tx), got)
			}
			if !b.idle() || b.selected() {
				t.Errorf("%#02x, %d of %d bytes: busy or selected after Wait", tx[0], n, len(tx))
			}
		}
	}
}

func TestWaitStopsTheDMA(t *testing.T) {
	b := newBoard(t, 0)
	b.regs[dmaControl] = 0x5
	b.flash().Wait()
	if got := b.regs[dmaControl]; got != 0 {
		t.Errorf("FMC80 = %#x", got)
	}
}

// TestWaitMindsTheFilters: a filter turns off commands, but only a chip that has
// them. The AST2700 has the read timing of a chip select in their place.
func TestWaitMindsTheFilters(t *testing.T) {
	for _, tt := range []struct {
		filters bool
		want    Result
	}{{true, Unknown}, {false, Idle}} {
		b := newBoard(t, 0)
		b.filters = tt.filters
		b.regs[cmdFilter] = cmdFilterOn
		if got := b.flash().Wait(); got != tt.want {
			t.Errorf("filters %v: Wait = %v, want %v", tt.filters, got, tt.want)
		}
	}
	for i := range 8 {
		b := newBoard(t, 0)
		b.filters = true
		b.regs[addrFilter] = 2 << (2 * i)
		if got := b.flash().Wait(); got != Unknown {
			t.Errorf("address filter %d: Wait = %v, want %v", i, got, Unknown)
		}
	}
}

// quiet is a flash that is always idle, without the allocations of the model.
type quiet struct{ left time.Duration }

func (*quiet) Read(uint32) uint32 { return ce0WriteEnable &^ cmdFilterOn }

func (*quiet) Write(uint32, uint32) {}

func (*quiet) Read8(uint32) uint8 { return 0 }

func (*quiet) Write8(uint32, uint8) {}

func (q *quiet) Start(d time.Duration) { q.left = d }

func (q *quiet) Remaining() time.Duration { q.left -= time.Microsecond; return q.left }

func TestWaitDoesNotAllocate(t *testing.T) {
	q := &quiet{}
	f := &Flash{Registers: q, Memory: q, Watchdog: q}
	if n := testing.AllocsPerRun(100, func() { f.Wait() }); n != 0 {
		t.Errorf("%v allocations", n)
	}
}
