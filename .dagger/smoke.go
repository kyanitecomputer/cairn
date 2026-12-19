// SPDX-License-Identifier: Apache-2.0 OR MIT

package main

import (
	"fmt"
	"strings"
)

// smokeBoot is printed by the console once per boot, when it takes input.
const smokeBoot = "Type 'help' for commands."

// smokeStep types a console line once femu saw the trigger in the serial
// output. femu works through the steps in order, each after the previous
// input went in, and takes \r, \n and \xNN escapes in both fields.
type smokeStep struct{ after, send string }

// smokeSteps is the fault-injection matrix of the resilience gate. Boot 1
// injects the faults the supervisor contains, then restarts the BMC; the
// following boots each end in a reset the supervisor cannot prevent; the last
// one trips its restart limit, which the contained faults stay under.
var smokeSteps = []smokeStep{
	// Boot 1.
	{smokeBoot, `help\r`},
	{"restart the device", `fault panic-child\r`},
	{`panicked: injected fault`, `fault goexit-child\r`},
	{`exited via runtime.Goexit`, `fault nilderef\r`},
	// The child must run again after the memory fault: it takes this one.
	{`panicked: unhandled exception: DATA_ABORT`, `fault panic-child\r`},
	{`panicked: injected fault`, `show tree\r`},
	{`\ncairn#`, `reboot\r`},
	// Boot 2, after the restart: the supervisor loop stalls.
	{smokeBoot, `fault stall-root\r`},
	// Boot 3, after the watchdog reset.
	{smokeBoot, `retain\r`},
	{`crash record 64 KiB`, `fault fatal\r`},
	// Boot 4, after the runtime's fatal error.
	{smokeBoot, `fault panic-unguarded\r`},
	// Boot 5, after a panic outside the supervisor's guard.
	{smokeBoot, `show system\r`},
	{`reset by crash (wdt1)`, `fault storm\r`},
	// Boot 6, after the child exceeded the restart limit.
	{smokeBoot, `show system\r`},
}

// smokeFinal ends the run: the last boot's reset as show system reports it.
const smokeFinal = "Boot:        #6, reset by crash (wdt1)"

// smokeWant is what the console output must show, in this order.
var smokeWant = []string{
	smokeBanner,
	// Contained: logged and restarted, and the child runs again after.
	`child "faults" panicked: injected fault`,
	`child "faults" exited via runtime.Goexit`,
	`child "faults" panicked: unhandled exception: DATA_ABORT`,
	`child "faults" panicked: injected fault`,
	"cairn (one_for_one)",
	// Boot 2.
	"Rebooting...",
	"reset reason: software",
	"the supervisor loop is blocked",
	"watchdog: pulse stopped",
	// Boot 3: reset reason and the retained record's state, no crash.
	"reset reason: watchdog",
	"retained: 0x9a700000",
	"boot 3, reset by watchdog",
	"fatal error: sync: unlock of unlocked mutex",
	// Boot 4: the record survived the reset and is shown.
	"reset reason: crash",
	"previous boot crashed",
	"fatal error: sync: unlock of unlocked mutex",
	"fault.go",
	// Boot 5.
	"reset reason: crash",
	"previous boot crashed",
	"panic: injected panic in a goroutine of the runtime timer",
	"Boot:        #5, reset by crash (wdt1)",
	// The restart limit: the tree fails and the next boot shows why.
	`child "faults" panicked: injected storm`,
	"exceeded 5 restarts within 1m0s",
	"reset reason: crash",
	"previous boot crashed",
	`supervisor failed: supervise: child "faults" exceeded 5 restarts within 1m0s`,
	smokeFinal,
}

// smokeNoCrash are pairs of lines between which the console must not report
// a crash: the boots after a restart and after a watchdog reset have no crash
// record, and neither do the faults the supervisor contained before them.
var smokeNoCrash = [][2]string{
	{"reset reason: software", "the supervisor loop is blocked"},
	{"reset reason: watchdog", "fatal error: sync: unlock"},
}

// femuArgs returns the femu arguments that play smokeSteps and end the run
// once smokeFinal shows; the image goes last.
func femuArgs(machine, maxInstructions string) []string {
	args := []string{"femu", "--machine", machine, "--no-trace", "--max-instructions", maxInstructions}
	for _, s := range smokeSteps {
		args = append(args, "--serial-send", s.after+"="+s.send)
	}
	return append(args, "--expect-serial", smokeFinal)
}

// checkSmoke reports the first thing smokeWant or smokeNoCrash expects that
// the console output lacks.
func checkSmoke(console string) error {
	rest := console
	for _, w := range smokeWant {
		i := strings.Index(rest, w)
		if i < 0 {
			return fmt.Errorf("smoke: console never showed %q after the previous check", w)
		}
		rest = rest[i+len(w):]
	}
	for _, p := range smokeNoCrash {
		i := strings.Index(console, p[0])
		if i < 0 {
			continue
		}
		seg := console[i:]
		if j := strings.Index(seg, p[1]); j >= 0 && strings.Contains(seg[:j], "previous boot crashed") {
			return fmt.Errorf("smoke: a crash was reported after %q", p[0])
		}
	}
	return nil
}
