// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && lab

package console

import (
	"fmt"
	"strconv"
	"time"

	tboard "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"

	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/gpiowatch"
	"src.kyanite.computer/core/console"
)

const (
	gpioBase       = 0x1e780000
	gpioWatchMax   = 300 // seconds
	gpioWatchPause = time.Millisecond
)

func init() {
	labCommands = append(labCommands, func(Options) console.Command { return gpioCmd() })
}

// gpioCmd implements gpio watch, which samples the GPIO data registers and
// writes none.
func gpioCmd() console.Command {
	usage := fmt.Sprintf("usage: gpio watch <seconds, 1..%d>", gpioWatchMax)
	return console.Command{
		Name: "gpio",
		Help: "gpio watch <seconds> — sample all GPIO inputs, then print the changes with their time and the tach edges; the console is blocked meanwhile, any key stops",
		Run: func(args []string) (string, error) {
			if len(args) != 2 || args[0] != "watch" {
				return usage, nil
			}
			sec, err := strconv.Atoi(args[1])
			if err != nil || sec < 1 || sec > gpioWatchMax {
				return usage, nil
			}
			Say(fmt.Sprintf("watching the GPIOs for %d s, any key stops", sec))
			gpioWatch(time.Duration(sec) * time.Second).Report(func(line string) {
				Say(line)
				// The UART is polled: give the other goroutines a turn.
				time.Sleep(time.Millisecond)
			})
			return "", nil
		},
	}
}

// gpioWatch prints nothing while it samples, as a line takes milliseconds.
func gpioWatch(d time.Duration) *gpiowatch.Watch {
	w := gpiowatch.New()
	start := time.Now()
	for {
		at := time.Since(start)
		var s gpiowatch.Sample
		for i, off := range gpiowatch.Offsets {
			s[i] = read32(gpioBase + uint64(off))
		}
		w.Add(at, s)
		if _, key := tboard.UART5.Rx(); key || at >= d {
			return w
		}
		time.Sleep(gpioWatchPause)
	}
}
