// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && lab

package console

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	tboard "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"

	mjstore "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/store"
	"src.kyanite.computer/core/console"
)

const (
	stressDefault = 60 * time.Second
	stressMax     = 10 * time.Minute
)

func init() {
	labCommands = append(labCommands, storestressCmd)
}

// storestressCmd implements storestress: writes to the flash store that a
// reset or a power cut can hit, and the check after the boot.
func storestressCmd(opt Options) console.Command {
	const usage = "usage: storestress [seconds]|check|clean"
	var running atomic.Bool
	return console.Command{
		Name: "storestress",
		Help: "storestress [seconds]|check|clean — write numbered records to the flash store in the background, for a reset or a power cut; after the boot, check has to name the last \"stored\" one or the one after it",
		Run: func(args []string) (string, error) {
			if opt.Store == nil || opt.Store.KV() == nil {
				return "", errors.New("the flash store is not mounted")
			}
			kv := opt.Store.KV()
			if len(args) > 1 {
				return usage, nil
			}
			if len(args) == 1 && args[0] == "check" {
				n, err := mjstore.StressCheck(kv)
				if err != nil {
					return "", fmt.Errorf("STORE STRESS FAILED: %w", err)
				}
				return fmt.Sprintf("store stress: ok, last record %d", n), nil
			}
			if len(args) == 1 && args[0] == "clean" {
				return "store stress: records deleted", mjstore.StressClean(kv)
			}
			d := stressDefault
			if len(args) == 1 {
				sec, err := strconv.Atoi(args[0])
				if err != nil || sec < 1 || time.Duration(sec)*time.Second > stressMax {
					return usage, nil
				}
				d = time.Duration(sec) * time.Second
			}
			if !running.CompareAndSwap(false, true) {
				return "", errors.New("the store stress runs already")
			}
			go func() {
				defer running.Store(false)
				ctx, cancel := context.WithTimeout(context.Background(), d)
				defer cancel()
				var last uint64
				start := time.Now()
				var slowest time.Duration
				at := start
				// Straight to the UART, as the log may drop or delay lines. The
				// line end shows that a reset did not cut the number.
				err := mjstore.Stress(ctx, kv, func(n uint64) {
					last = n
					slowest, at = max(slowest, time.Since(at)), time.Now()
					tboard.UART5.Write(fmt.Appendf(nil, "stored %d\r\n", n))
				})
				slog.Info("store stress ended", "last", last, "slowest_write", slowest.Round(time.Millisecond),
					"took", time.Since(start).Round(time.Millisecond), "compactions", kv.Stats().Compactions, "err", err)
			}()
			return fmt.Sprintf("store stress: writing for %s, each whole \"stored\" line is a record that has to survive", d), nil
		},
	}
}
