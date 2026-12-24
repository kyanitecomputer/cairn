//go:build tamago

package console

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"time"

	tboard "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"
	"github.com/usbarmory/tamago/soc/aspeed/ast2500"
	"src.kyanite.computer/cairn/pkg/passhash"
	"src.kyanite.computer/core/console"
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

// wdtCmd implements wdt: the state of the watchdog and its feeder.
func wdtCmd(opt Options) console.Command {
	return console.Command{
		Name: "wdt",
		Help: "wdt — watchdog status; fault stall-root and fault hang test it",
		Run: func(args []string) (string, error) {
			if len(args) != 0 {
				return "usage: wdt", nil
			}
			st := opt.Feeder.Stats()
			out := fmt.Sprintf("watchdog: %s left of %s, %d kicks, %d withheld",
				opt.Watchdog.Remaining().Round(time.Millisecond), opt.Watchdog.Timeout(), st.Kicks, st.Withheld)
			if st.Stalled {
				out += ", the supervisor loop stopped: no longer kicking"
			}
			if !st.LastKick.IsZero() {
				out += fmt.Sprintf(", last kick %s ago", time.Since(st.LastKick).Round(time.Millisecond))
			}
			return out, nil
		},
	}
}

// hashbenchCmd implements hashbench [passes [KiB]]: how long one argon2id
// hash takes on this core and how much heap it asks for, to size the cost of
// the account passwords.
func hashbenchCmd() console.Command {
	return console.Command{
		Name: "hashbench",
		Help: "hashbench [sha|passes [KiB]] — time one argon2id hash and its heap use (sizes the cost of account passwords)",
		Run: func(args []string) (string, error) {
			if len(args) == 1 && args[0] == "sha" {
				return sha256Bench(), nil
			}
			cfg := passhash.DefaultConfig()
			var vals []uint64
			for _, a := range args {
				v, err := strconv.ParseUint(a, 10, 32)
				if err != nil || len(vals) == 2 {
					return "usage: hashbench [sha|passes [KiB]]", nil
				}
				vals = append(vals, v)
			}
			if len(vals) > 0 {
				cfg.Time = uint32(vals[0])
			}
			if len(vals) > 1 {
				cfg.MemoryKiB = uint32(vals[1])
			}
			h, err := passhash.New(cfg)
			if err != nil {
				return "", err
			}
			cfg = h.Config() // with the defaults of what was 0
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			t0 := time.Now()
			hash, err := h.Hash("correct horse battery")
			took := time.Since(t0)
			if err != nil {
				return "", err
			}
			runtime.ReadMemStats(&after)
			t1 := time.Now()
			ok := h.Verify(hash, "correct horse battery")
			verify := time.Since(t1)
			return fmt.Sprintf("argon2id t=%d m=%d KiB p=%d: hash %s, verify %s (match %v)\nheap: %d KiB allocated by the hash, system heap %d -> %d KiB",
				cfg.Time, cfg.MemoryKiB, cfg.Threads, took.Round(time.Millisecond), verify.Round(time.Millisecond), ok,
				(after.TotalAlloc-before.TotalAlloc)>>10, before.HeapSys>>10, after.HeapSys>>10), nil
		},
	}
}

// sha256Bench hashes 2 MiB as the MMU test did on the board, where it took
// 0.254 s with the caches on, so that a time in the emulator can be scaled to
// what the board does.
func sha256Bench() string {
	buf := make([]byte, 1<<20)
	t0 := time.Now()
	for range 2 {
		sha256.Sum256(buf)
	}
	return fmt.Sprintf("sha256 of 2 MiB: %s (0.254 s on the board with the caches on)", time.Since(t0).Round(time.Millisecond))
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
				for range min(n, rngMaxRaw) {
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
