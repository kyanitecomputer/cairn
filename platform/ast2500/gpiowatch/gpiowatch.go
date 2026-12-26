// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package gpiowatch finds the changes in samples of the AST2500's GPIO data
// registers. It accesses no hardware.
package gpiowatch

import (
	"fmt"
	"strings"
	"time"
)

const (
	banks = 8
	pins  = (banks-1)*32 + 8 // the last bank has only port AC

	// signalChanges is how many changes of each named pin are kept. A pin
	// has its own share, so that a noisy one cannot displace another.
	signalChanges = 12
	// otherChanges and otherTotal bound the pins without a name: many carry
	// a clock or a bus.
	otherChanges = 4
	otherTotal   = 64

	perLine = 10
)

// Offsets are the data registers of the banks from the base of the GPIO
// controller. Reading them has no side effect (AST2500 datasheet, GPIO
// Controller).
var Offsets = [banks]uint32{0x000, 0x020, 0x070, 0x078, 0x080, 0x088, 0x1e0, 0x1e8}

// Sample holds one reading of each register of Offsets.
type Sample [banks]uint32

// signals names the pins of the MJ11-EC1 that power control is about, by GPIO
// number. The names come from the vendor firmware.
var signals = map[int]string{
	3: "BMC_READY#", 24: "PWRBTN_IN#", 25: "PWRBTN_OUT#", 26: "RSTBTN_IN#", 27: "RSTBTN_OUT#",
	28: "NMI_IN#", 29: "NMI_OUT#", 34: "PROCHOT", 48: "LED_HEARTBEAT#", 49: "LED_ID#",
	50: "LED_GREEN#", 51: "LED_AMBER#", 56: "PGOOD", 120: "CPU_PRESENT", 121: "THERMTRIP",
	134: "IDBTN#", 138: "THERMTRIP_CLR#", 231: "LPCRST#",
}

// Tach inputs 0 to 7 are the pins of port O.
const (
	tachFirst = 112
	tachCount = 8
)

// PinName returns the port and bit of a GPIO number, such as H0 for 56.
func PinName(pin int) string {
	port := pin / 8
	if port < 26 {
		return fmt.Sprintf("%c%d", 'A'+port, pin%8)
	}
	return fmt.Sprintf("A%c%d", 'A'+port-26, pin%8)
}

type change struct {
	at  time.Duration
	pin int
	to  uint32
}

type pinCount struct {
	changes     int
	rises       int
	first, last time.Duration // rising edges
}

// Watch counts the changes between samples and keeps the first ones of each
// pin. Its size does not depend on how much changes.
type Watch struct {
	last    Sample
	samples int
	at      time.Duration
	gap     time.Duration
	gapAt   time.Duration
	counts  [pins]pinCount
	kept    []change
	others  int
}

// New returns a Watch without samples.
func New() *Watch {
	return &Watch{kept: make([]change, 0, len(signals)*signalChanges+otherTotal)}
}

// Add takes the sample read at a time since the start. The first one is what
// the others are compared with.
func (w *Watch) Add(at time.Duration, s Sample) {
	if w.samples > 0 {
		if gap := at - w.at; gap > w.gap {
			w.gap, w.gapAt = gap, w.at
		}
		for bank, v := range s {
			diff := v ^ w.last[bank]
			for bit := 0; diff != 0; bit, diff = bit+1, diff>>1 {
				if pin := bank*32 + bit; diff&1 != 0 && pin < pins {
					w.change(change{at, pin, v >> bit & 1})
				}
			}
		}
	}
	w.last, w.at = s, at
	w.samples++
}

func (w *Watch) change(c change) {
	n := &w.counts[c.pin]
	n.changes++
	if c.to == 1 {
		if n.rises == 0 {
			n.first = c.at
		}
		n.rises++
		n.last = c.at
	}
	if signals[c.pin] != "" {
		if n.changes <= signalChanges {
			w.kept = append(w.kept, c)
		}
	} else if n.changes <= otherChanges && w.others < otherTotal {
		w.others++
		w.kept = append(w.kept, c)
	}
}

// hertz is the frequency of the rising edges, 0 with fewer than two.
func (n pinCount) hertz() float64 {
	if n.rises < 2 || n.last <= n.first {
		return 0
	}
	return float64(n.rises-1) / (n.last - n.first).Seconds()
}

// Report passes the result to say line by line: the kept changes in order, the
// count of each pin that changed, the tach inputs, and how well the pins were
// sampled.
func (w *Watch) Report(say func(string)) {
	for _, c := range w.kept {
		name := PinName(c.pin)
		if s := signals[c.pin]; s != "" {
			name += " " + s
		}
		say(fmt.Sprintf("%s %d→%d at %.3f s", name, 1-c.to, c.to, c.at.Seconds()))
	}

	var counts []string
	total := 0
	for pin, n := range w.counts {
		if n.changes > 0 {
			total += n.changes
			counts = append(counts, fmt.Sprintf("%s %d", PinName(pin), n.changes))
		}
	}
	say(fmt.Sprintf("changes: %d on %d pins, the first %d shown", total, len(counts), len(w.kept)))
	for len(counts) > 0 {
		n := min(perLine, len(counts))
		say("  " + strings.Join(counts[:n], ", "))
		counts = counts[n:]
	}

	rate := 0.0
	if w.at > 0 {
		rate = float64(w.samples-1) / w.at.Seconds()
	}
	tach := false
	for i := range tachCount {
		if n := w.counts[tachFirst+i]; n.changes > 0 {
			tach = true
			say(fmt.Sprintf("tach %d: %d edges, %.1f Hz", i, n.changes, n.hertz()))
		}
	}
	if tach {
		// Aliasing: the value itself cannot tell whether this happened.
		say(fmt.Sprintf("a tach above %.0f Hz, half the sampling rate, shows a lower value here", rate/2))
	}
	say(fmt.Sprintf("sampled %d times in %.3f s, %.0f/s, longest gap %.1f ms at %.3f s: a shorter pulse can be missing",
		w.samples, w.at.Seconds(), rate, float64(w.gap)/float64(time.Millisecond), w.gapAt.Seconds()))
}
