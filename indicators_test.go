// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"sync"
	"testing"

	"src.kyanite.computer/cairn/pkg/indicator"
)

// lamps are LEDs whose driver may fail to open.
type lamps struct {
	broken error

	mu  sync.Mutex
	lit map[indicator.LED]bool
}

func (l *lamps) Open() (indicator.Driver, error) { return l, l.broken }

func (*lamps) Held() (bool, error) { return false, nil }

func (l *lamps) Set(led indicator.LED, lit bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lit == nil {
		l.lit = make(map[indicator.LED]bool)
	}
	l.lit[led] = lit
	return nil
}

func (l *lamps) is(led indicator.LED, lit bool) func() bool {
	return func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		got, ok := l.lit[led]
		return ok && got == lit
	}
}

// TestLEDs goes from the console over the bus to the location LED, and from the
// state of the host and the BMC to the others.
func TestLEDs(t *testing.T) {
	p := newPlatform()
	l := &lamps{}
	cfg := board(p)
	cfg.Host.Lines, cfg.Indicators = &buttons{on: true}, l
	b := start(t, cfg)
	eventually(t, "the power LED is on", l.is(indicator.Power, true))
	eventually(t, "nothing is wrong", l.is(indicator.Fault, false))
	eventually(t, "the heartbeat", l.is(indicator.Heartbeat, true))
	p.typeUntil(t, "identify on", "location LED: on")
	eventually(t, "the location LED is on", l.is(indicator.Location, true))
	b.report(partStore, errBroken)
	eventually(t, "the fault LED is on", l.is(indicator.Fault, true))
}

func TestBrokenLEDs(t *testing.T) {
	cfg := board(newPlatform())
	cfg.Indicators = &lamps{broken: errBroken}
	b := start(t, cfg)
	if ps := b.bmc.Status().Problems; len(ps) != 1 || ps[0].Part != partLEDs {
		t.Errorf("problems = %v", ps)
	}
}
