// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package crash

import (
	"fmt"

	"src.kyanite.computer/core/crashrec"
)

// Cause sorts the reset flags of a chip. powerOn, external and watchdogs are the
// flags that it has for each, and raw is what retain shows of them.
//
// The power-on flag outranks the others: Cairn clears the flags on every boot,
// so it is only still set on the first boot after power-on, where the reset that
// a loader made may show up next to it.
func Cause[F interface {
	~uint32 | ~uint64
	fmt.Stringer
}](status, powerOn, external, watchdogs F, raw uint32) crashrec.Reset {
	r := crashrec.Reset{Raw: raw}
	switch {
	case status&powerOn != 0:
		r.Reason, r.Source = crashrec.ReasonPowerOn, powerOn.String()
	case status&external != 0:
		r.Reason, r.Source = crashrec.ReasonExternal, external.String()
	case status&watchdogs != 0:
		r.Reason, r.Source = crashrec.ReasonWatchdog, (status & watchdogs).String()
	}
	return r
}

// ResetWords describes why the BMC started.
func ResetWords(r crashrec.Reset) string {
	if r.Source == "" {
		return r.Reason.String()
	}
	return fmt.Sprintf("%s (%s)", r.Reason, r.Source)
}
