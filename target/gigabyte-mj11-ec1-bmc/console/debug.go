//go:build tamago

package console

import (
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"
	"time"

	tboard "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"
	"github.com/usbarmory/tamago/soc/aspeed/ast2500"
	"src.kyanite.computer/core/console"

	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/watchdog"
)

// Bring-up limits on the output of a command.
const (
	rngMaxBytes = 64
	rngMaxRaw   = 256
	sleepMaxMs  = 60_000
)

const (
	// testIRQ is the VIC source of the interrupt dispatch test, the
	// software triggered coprocessor interrupt, which the BMC does not use.
	testIRQ = 45
	// irqTestTimeout bounds the wait for the handler of the test interrupt.
	irqTestTimeout = 100 * time.Millisecond
)

// wdtCmd implements wdt [pause]: watchdog status, and a way to test it.
func wdtCmd(wd *watchdog.Watchdog) console.Command {
	return console.Command{
		Name: "wdt",
		Help: "wdt [pause] — watchdog status; pause stops restarting it, the BMC then resets",
		Run: func(args []string) (string, error) {
			if len(args) == 1 && args[0] == "pause" {
				wd.Pause()
				return fmt.Sprintf("watchdog paused, reset in at most %s", wd.Remaining().Round(time.Second)), nil
			}
			if len(args) != 0 {
				return "usage: wdt [pause]", nil
			}
			return fmt.Sprintf("watchdog: %s left of %s", wd.Remaining().Round(time.Millisecond), wd.Timeout), nil
		},
	}
}

// rngCmd implements rng [get|raw] [count]: checks of the random number
// generator on the hardware.
func rngCmd() console.Command {
	return console.Command{
		Name: "rng",
		Help: "rng [get [bytes]|raw [words]] — random generator status, crypto/rand and raw samples",
		Run: func(args []string) (out string, err error) {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("%v", r)
				}
			}()

			if len(args) == 0 {
				if err := ast2500.RNGError(); err != nil {
					return "", err
				}
				return "startup health tests passed", nil
			}

			n := 8
			if len(args) > 1 {
				var cerr error
				if n, cerr = strconv.Atoi(args[1]); cerr != nil || n < 1 {
					return "count must be a positive number", nil
				}
			}

			switch args[0] {
			case "get":
				b := make([]byte, min(n, rngMaxBytes))
				if _, err := rand.Read(b); err != nil {
					return "", err
				}
				return fmt.Sprintf("%x", b), nil
			case "raw":
				var b strings.Builder
				for i := 0; i < min(n, rngMaxRaw); i++ {
					fmt.Fprintf(&b, "%08x\n", ast2500.SampleRNG())
				}
				return strings.TrimSuffix(b.String(), "\n"), nil
			}

			return "usage: rng [get [bytes]|raw [words]]", nil
		},
	}
}

// irqCmd implements irq test: it raises a VIC source by software and waits
// for its handler, which runs after the IRQ exception woke the interrupt
// service goroutine.
func irqCmd() console.Command {
	return console.Command{
		Name: "irq",
		Help: "irq test — raise a VIC interrupt by software and time its handler",
		Run: func(args []string) (string, error) {
			if len(args) != 1 || args[0] != "test" {
				return "usage: irq test", nil
			}

			handled := make(chan time.Time, 1)
			tboard.VIC.Register(testIRQ, func() { handled <- time.Now() })
			tboard.VIC.EnableIRQ(testIRQ)
			defer tboard.VIC.DisableIRQ(testIRQ)

			start := time.Now()
			tboard.VIC.TriggerIRQ(testIRQ)

			select {
			case at := <-handled:
				return fmt.Sprintf("irq %d handled after %s", testIRQ, at.Sub(start)), nil
			case <-time.After(irqTestTimeout):
				return "", fmt.Errorf("irq %d not handled within %s", testIRQ, irqTestTimeout)
			}
		},
	}
}

// sleepCmd implements sleep <ms>: it waits idle and reports how long that took
// on the runtime clock, which a stopwatch checks against the real time.
func sleepCmd() console.Command {
	return console.Command{
		Name: "sleep",
		Help: "sleep <ms> — wait, then report the time slept and the CPU idle time during it",
		Run: func(args []string) (string, error) {
			ms, err := strconv.Atoi(strings.Join(args, ""))
			if err != nil || ms < 1 || ms > sleepMaxMs {
				return fmt.Sprintf("usage: sleep <1..%d ms>", sleepMaxMs), nil
			}

			idle := ast2500.IdleTime()
			start := time.Now()
			time.Sleep(time.Duration(ms) * time.Millisecond)

			return fmt.Sprintf("slept %s, CPU idle %s", time.Since(start).Round(time.Microsecond),
				time.Duration(ast2500.IdleTime()-idle).Round(time.Microsecond)), nil
		},
	}
}
