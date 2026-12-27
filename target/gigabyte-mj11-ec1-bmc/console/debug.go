//go:build tamago

package console

import (
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/usbarmory/tamago/soc/aspeed/ast2500"
	"src.kyanite.computer/core/console"
)

// Bring-up limits on the output of a command.
const (
	rngMaxBytes = 64
	rngMaxRaw   = 256
)

// wdtCmd implements wdt: the state of the watchdog and its feeder.
func wdtCmd(opt Options) console.Command {
	return console.Command{
		Name: "wdt",
		Help: "wdt — watchdog status and what feeds it",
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
