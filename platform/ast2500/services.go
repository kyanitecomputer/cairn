// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2500

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"
	"unsafe"

	soc "github.com/usbarmory/tamago/soc/aspeed/ast2500"

	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/operator"
)

// Services implements [cairn.Services].
func (s *SoC) Services() []operator.Service {
	return []operator.Service{operator.PermanentFunc("irq", s.serveInterrupts)}
}

// serveInterrupts handles the interrupts. It does not return.
func (s *SoC) serveInterrupts(context.Context) error {
	s.irqUp.Store(true)
	soc.ARM.ServiceInterrupts(soc.VIC.Service)
	return nil
}

// Limits on the output of rng.
const (
	rngMaxBytes = 64
	rngMaxRaw   = 256
)

// Commands implements [cairn.Commands].
func (s *SoC) Commands() []console.Command { return []console.Command{s.retainCommand(), rngCommand()} }

// retainCommand implements retain: the state of the memory that survives a reset.
func (s *SoC) retainCommand() console.Command {
	return console.Command{
		Name: "retain",
		Help: "retain — retained memory: state of the crash record",
		Run: func([]string) (string, error) {
			mem := s.cfg.Retained
			return fmt.Sprintf("retained: %#x, %d KiB, crash record %d KiB, %d bytes of output this boot\n"+
				"boot %d, reset by %s, raw status %#x",
				uintptr(unsafe.Pointer(unsafe.SliceData(mem))), len(mem)>>10, recordSize>>10, s.crash.Writer().Len(),
				s.crash.Boot(), resetWords(s.crash.Reset()), s.crash.Reset().Raw), nil
		},
	}
}

// rngCommand implements rng [get|raw] [count]: checks of the random number
// generator on the hardware.
func rngCommand() console.Command {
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
				if err := soc.RNGError(); err != nil {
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
					fmt.Fprintf(&b, "%08x\n", soc.SampleRNG())
				}
				return strings.TrimSuffix(b.String(), "\n"), nil
			}

			return "usage: rng [get [bytes]|raw [words]]", nil
		},
	}
}
