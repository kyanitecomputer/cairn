// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package chip

import (
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"
	"unsafe"

	"src.kyanite.computer/cairn/platform/internal/crash"
	"src.kyanite.computer/core/console"
)

// Limits on the output of rng.
const (
	rngMaxBytes = 64
	rngMaxRaw   = 256
)

// Commands implements [cairn.Commands].
func (c *Chip) Commands() []console.Command {
	return []console.Command{c.retainCommand(), c.rngCommand()}
}

// retainCommand implements retain: the state of the memory that survives a reset.
func (c *Chip) retainCommand() console.Command {
	return console.Command{
		Name: "retain",
		Help: "retain — retained memory: state of the crash record",
		Run: func([]string) (string, error) {
			mem := c.cfg.Retained
			return fmt.Sprintf("retained: %#x, %d KiB, crash record %d KiB, %d bytes of output this boot\n"+
				"boot %d, reset by %s, raw status %#x",
				uintptr(unsafe.Pointer(unsafe.SliceData(mem))), len(mem)>>10, recordSize>>10, c.crash.Writer().Len(),
				c.crash.Boot(), crash.ResetWords(c.crash.Reset()), c.crash.Reset().Raw), nil
		},
	}
}

// rngCommand implements rng [get|raw] [count]: checks of the random number
// generator on the hardware.
func (c *Chip) rngCommand() console.Command {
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
				if err := c.hw.RNGError(); err != nil {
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
					fmt.Fprintf(&b, "%08x\n", c.hw.SampleRNG())
				}
				return strings.TrimSuffix(b.String(), "\n"), nil
			}

			return "usage: rng [get [bytes]|raw [words]]", nil
		},
	}
}
