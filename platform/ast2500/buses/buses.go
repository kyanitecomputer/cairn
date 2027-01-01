// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package buses shares the I2C buses of the AST2500, as a controller can only
// have one driver. A channel of a switch has a bus number of its own.
package buses

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"src.kyanite.computer/aspeed-go/hal/i2c"
	"src.kyanite.computer/aspeed-go/hal/i2c/pca954x"
	hali2c "src.kyanite.computer/embedded-go-hal/i2c"
)

const (
	// timeout is how long SMBus allows a part to hold the clock.
	timeout = 25 * time.Millisecond
	// rest is how long a stuck bus is left alone. The driver finds out by
	// polling, and nothing else runs meanwhile.
	rest = 10 * time.Second
)

// ErrBus reports a bus that the board does not have.
var ErrBus = errors.New("buses: no such I2C bus")

// Channel is a channel of a PCA954x switch. Only the ones that a board lists can
// be reached.
type Channel struct {
	// Number is the one the channel gets as a bus. It is above those of the chip.
	Number uint32
	// Bus and Addr are where the switch is, and Channel is which one of it.
	Bus     uint32
	Addr    uint16
	Channel uint8
}

// Buses opens the buses at their first use.
type Buses struct {
	channels []Channel
	open     func(n int) (hali2c.Bus, error)

	mu     sync.Mutex
	opened map[uint32]hali2c.Bus
}

// New returns the buses of a board.
func New(channels ...Channel) *Buses { return newBuses(openController, channels) }

func newBuses(open func(int) (hali2c.Bus, error), channels []Channel) *Buses {
	return &Buses{channels: channels, open: open, opened: make(map[uint32]hali2c.Bus)}
}

// Bus returns bus n: one of the chip, counted from 1 as in the datasheet, or a
// [Channel].
func (b *Buses) Bus(n uint32) (hali2c.Bus, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bus(n)
}

func (b *Buses) bus(n uint32) (hali2c.Bus, error) {
	if bus := b.opened[n]; bus != nil {
		return bus, nil
	}
	var bus hali2c.Bus
	var err error
	if n >= 1 && n <= i2c.NumBuses {
		if bus, err = b.open(int(n)); err == nil {
			bus = &patient{bus: bus}
		}
	} else {
		bus, err = b.channel(n)
	}
	if err != nil {
		return nil, err
	}
	b.opened[n] = bus
	return bus, nil
}

// channel opens all channels of the switch that n is on, as they share a lock.
func (b *Buses) channel(n uint32) (hali2c.Bus, error) {
	var at *Channel
	for i := range b.channels {
		if b.channels[i].Number == n {
			at = &b.channels[i]
		}
	}
	if at == nil || at.Bus < 1 || at.Bus > i2c.NumBuses {
		return nil, fmt.Errorf("%w: %d", ErrBus, n)
	}
	parent, err := b.bus(at.Bus)
	if err != nil {
		return nil, err
	}
	cfg := pca954x.Config{Bus: parent, Addr: at.Addr}
	var same []Channel
	for _, c := range b.channels {
		if c.Bus == at.Bus && c.Addr == at.Addr {
			same = append(same, c)
			cfg.Channels = append(cfg.Channels, c.Channel)
		}
	}
	s, err := pca954x.New(cfg)
	if err != nil {
		return nil, err
	}
	for _, c := range same {
		if b.opened[c.Number], err = s.Channel(c.Channel); err != nil {
			return nil, err
		}
	}
	return b.opened[n], nil
}

func openController(n int) (hali2c.Bus, error) {
	var scu i2c.SCU
	scu.ReleaseReset()
	if err := scu.EnablePins(n); err != nil {
		return nil, err
	}
	cfg := i2c.DefaultConfig()
	cfg.Bus, cfg.APBClockHz, cfg.Timeout = n, scu.APBClockHz(), timeout
	return i2c.New(cfg)
}

// patient is a bus that is left alone for a while when it is stuck.
type patient struct {
	bus hali2c.Bus

	mu    sync.Mutex
	until time.Time
}

// Transaction implements [hali2c.Bus].
func (p *patient) Transaction(addr uint16, ops []hali2c.Operation) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Now().Before(p.until) {
		return i2c.ErrBusStuck
	}
	err := p.bus.Transaction(addr, ops)
	if errors.Is(err, i2c.ErrBusStuck) {
		p.until = time.Now().Add(rest)
	}
	return err
}
