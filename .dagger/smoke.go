// SPDX-License-Identifier: Apache-2.0 OR MIT

package main

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"dagger/cairn/internal/dagger"
)

// smokeBoot is printed by the console once per boot, when it takes input.
const smokeBoot = "Type 'help' for commands."

// faultStep types a console line once femu saw the trigger in the serial
// output. femu works through the steps in order, each after the previous
// input went in, and takes \r, \n and \xNN escapes in both fields.
type faultStep struct{ after, send string }

// faultSteps is the fault-injection matrix of the resilience gate. Boot 1
// injects the faults the supervisor contains, then restarts the BMC; the
// following boots each end in a reset the supervisor cannot prevent; the last
// one trips its restart limit, which the contained faults stay under.
var faultSteps = []faultStep{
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

// faultFinal ends the run: the last boot's reset as show system reports it.
const faultFinal = "Boot:        #6, reset by crash (wdt1)"

// faultWant is what the console output must show, in this order.
var faultWant = []string{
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
	faultFinal,
}

// faultNoCrash are pairs of lines between which the console must not report
// a crash: the boots after a restart and after a watchdog reset have no crash
// record, and neither do the faults the supervisor contained before them.
var faultNoCrash = [][2]string{
	{"reset reason: software", "the supervisor loop is blocked"},
	{"reset reason: watchdog", "fatal error: sync: unlock"},
}

// stressStored matches a line for a record that the store acknowledged, up to
// its end, as the reset may cut the last one, and stressFailed one for a record
// that it did not take. stressLast is what fault stored
// found after the boot.
var (
	stressStored = regexp.MustCompile(`stored (\d+)\r?\n`)
	stressFailed = regexp.MustCompile(`write \d+ failed: .*`)
	// smokeRail is a standby rail in show sensors, there without the host.
	smokeRail = regexp.MustCompile(`P_3V3A +3\.[1-5]\d\d V  ok`)
	// smokeTemperature is the processor or the board, while the host is on.
	smokeTemperature = regexp.MustCompile(`(?:CPU0_TEMP|MB_TEMP1) +[2-9]\d C`)
	stressLast       = regexp.MustCompile(`last record (\d+)`)
)

// checkStress compares the last record that was acknowledged before the
// watchdog reset with the last one that is stored after it. They are the same,
// or the reset came between a write and the line for it.
func checkStress(console string) error {
	before, after, ok := strings.Cut(console, "reset reason: watchdog")
	if failed := stressFailed.FindString(before); failed != "" {
		return fmt.Errorf("smoke: the store refused a record: %s", failed)
	}
	stored := stressStored.FindAllStringSubmatch(before, -1)
	found := stressLast.FindStringSubmatch(after)
	if !ok || len(stored) == 0 || found == nil {
		return fmt.Errorf("smoke: no records before and after a watchdog reset")
	}
	acked, err := strconv.ParseUint(stored[len(stored)-1][1], 10, 64)
	if err != nil {
		return fmt.Errorf("smoke: %w", err)
	}
	last, err := strconv.ParseUint(found[1], 10, 64)
	if err != nil {
		return fmt.Errorf("smoke: %w", err)
	}
	if last != acked && last != acked+1 {
		return fmt.Errorf("smoke: record %d was acknowledged before the reset, the last one after it is %d", acked, last)
	}
	return nil
}

// playFaults runs the image of runner with faultSteps and returns the console
// output. femu exits non-zero when the run does not end in faultFinal within
// the instruction budget; the console is checked either way, so that a failure
// shows it.
func playFaults(ctx context.Context, runner *dagger.Container, machine string) (string, error) {
	run := runner.WithExec(append([]string{"sh", "-c", `exec "$@" /image/*.pflash`, "sh"},
		faultArgs(machine, faultMaxInstructions)...),
		dagger.ContainerWithExecOpts{Expect: dagger.ReturnTypeAny})
	console, err := run.Stderr(ctx)
	if err != nil {
		return "", err
	}
	if err := checkFaults(console); err != nil {
		return "", fmt.Errorf("%w\n%s", err, console)
	}
	if code, err := run.ExitCode(ctx); err != nil || code != 0 {
		return "", fmt.Errorf("smoke: femu exited with %d (%v)\n%s", code, err, console)
	}
	return console, nil
}

// faultArgs returns the femu arguments that play faultSteps and end the run
// once faultFinal shows; the image goes last.
func faultArgs(machine, maxInstructions string) []string {
	args := []string{"femu", "--machine", machine, "--no-trace", "--max-instructions", maxInstructions}
	for _, s := range faultSteps {
		args = append(args, "--serial-send", s.after+"="+s.send)
	}
	return append(args, "--expect-serial", faultFinal)
}

// checkFaults reports the first thing faultWant or faultNoCrash expects that
// the console output lacks.
func checkFaults(console string) error {
	rest := console
	for _, w := range faultWant {
		i := strings.Index(rest, w)
		if i < 0 {
			return fmt.Errorf("smoke: console never showed %q after the previous check", w)
		}
		rest = rest[i+len(w):]
	}
	for _, p := range faultNoCrash {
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
