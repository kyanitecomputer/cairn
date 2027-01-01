// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package buses

import (
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/aspeed-go/hal/i2c"
	"src.kyanite.computer/aspeed-go/hal/i2c/pca954x"
	hali2c "src.kyanite.computer/embedded-go-hal/i2c"
)

// bus is an I2C bus with a switch at 0x71, whose channels have a part at 0x4c
// that answers with the mask.
type bus struct {
	mask  byte
	calls int
	err   error
}

func (b *bus) Transaction(addr uint16, ops []hali2c.Operation) error {
	b.calls++
	if b.err != nil {
		return b.err
	}
	if addr == 0x71 {
		b.mask = ops[0].Write[0]
	} else {
		ops[0].Read[0] = b.mask
	}
	return nil
}

// wires counts how often a bus is opened.
type wires struct {
	opened []int
	buses  map[int]*bus
	err    error
}

func (w *wires) open(n int) (hali2c.Bus, error) {
	if w.err != nil {
		return nil, w.err
	}
	w.opened = append(w.opened, n)
	w.buses[n] = &bus{}
	return w.buses[n], nil
}

func newWires() *wires { return &wires{buses: map[int]*bus{}} }

func read(t *testing.T, b *Buses, n uint32) byte {
	t.Helper()
	bus, err := b.Bus(n)
	if err != nil {
		t.Fatal(err)
	}
	var got [1]byte
	if err := hali2c.Read(bus, 0x4c, got[:]); err != nil {
		t.Errorf("bus %d: %v", n, err)
	}
	return got[0]
}

func TestBuses(t *testing.T) {
	w := newWires()
	b := newBuses(w.open, []Channel{
		{Number: 20, Bus: 5, Addr: 0x71, Channel: 0},
		{Number: 21, Bus: 5, Addr: 0x71, Channel: 3},
	})
	for range 2 {
		for n, want := range map[uint32]byte{5: 0, 8: 0, 20: 1, 21: 8} {
			if got := read(t, b, n); got != want {
				t.Errorf("bus %d: channels %#x are connected, want %#x", n, got, want)
			}
		}
	}
	slices.Sort(w.opened)
	if !slices.Equal(w.opened, []int{5, 8}) {
		t.Errorf("opened %v, want each once", w.opened)
	}
	first, _ := b.Bus(20)
	if err := hali2c.Write(first, 0x71, []byte{2}); !errors.Is(err, pca954x.ErrAddress) {
		t.Errorf("a write to the switch: %v", err)
	}
}

func TestNoBus(t *testing.T) {
	w := newWires()
	b := newBuses(w.open, []Channel{{Number: 20, Bus: 21, Addr: 0x71}, {Number: 21, Bus: 5, Addr: 0x10}})
	for n, want := range map[uint32]error{0: ErrBus, 15: ErrBus, 20: ErrBus, 21: pca954x.ErrConfig} {
		if _, err := b.Bus(n); !errors.Is(err, want) {
			t.Errorf("bus %d: %v, want %v", n, err, want)
		}
	}
	w.err = errors.New("the pins are in use")
	if _, err := b.Bus(3); !errors.Is(err, w.err) {
		t.Errorf("bus 3: %v", err)
	}
	w.err = nil
	read(t, b, 3)
}

func TestStuckBusRests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWires()
		b := newBuses(w.open, nil)
		read(t, b, 3)
		bus, _ := b.Bus(3)
		part := w.buses[3]
		part.err, part.calls = i2c.ErrBusStuck, 0
		for range 20 {
			if err := hali2c.Read(bus, 0x4c, make([]byte, 1)); !errors.Is(err, i2c.ErrBusStuck) {
				t.Errorf("a stuck bus: %v", err)
			}
			time.Sleep(time.Second)
		}
		if part.calls != 2 {
			t.Errorf("%d tries in 20 s", part.calls)
		}
		time.Sleep(rest)
		part.err, part.calls = i2c.ErrNACK, 0
		for range 3 {
			if err := hali2c.Read(bus, 0x4c, make([]byte, 1)); !errors.Is(err, i2c.ErrNACK) {
				t.Errorf("no such part: %v", err)
			}
		}
		if part.calls != 3 {
			t.Errorf("%d tries of a part that does not answer, want all 3", part.calls)
		}
	})
}
