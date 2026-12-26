// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package store

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/aspeed-go/hal/spinor/spinortest"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/flashidle"
)

// countdown is a watchdog that nobody feeds after the last kick.
type countdown struct {
	mu      sync.Mutex
	timeout time.Duration
	kicked  time.Time
}

func (c *countdown) kick(timeout time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timeout, c.kicked = timeout, time.Now()
}

func (c *countdown) left() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.timeout - time.Since(c.kicked)
}

func guarded(t *testing.T, erase time.Duration, wd *countdown) (*Store, *spinortest.Chip) {
	t.Helper()
	chipCfg := chipConfig()
	chipCfg.EraseTime64K = erase
	chip := spinortest.Erased(chipCfg, testChip)
	cfg := testConfig(chip)
	cfg.WatchdogLeft = wd.left
	cfg.Checksum = func(int64, int) (uint32, error) {
		time.Sleep(time.Second)
		return 0, nil
	}
	s, err := Attach(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s, chip
}

func chipBusy(t *testing.T, chip *spinortest.Chip) bool {
	t.Helper()
	var st [1]byte
	if err := chip.Command([]byte{0x05}, st[:]); err != nil {
		t.Fatal(err)
	}
	return st[0]&1 != 0
}

// TestNoWriteRunsWhenTheWatchdogExpires: the services erase, write and add up
// the boot area while nothing feeds the watchdog. The chip has to be idle when
// it expires, wherever in that work this is.
func TestNoWriteRunsWhenTheWatchdogExpires(t *testing.T) {
	for _, erase := range []time.Duration{150 * time.Millisecond, 730 * time.Millisecond, flashidle.MaxErase} {
		for _, timeout := range []time.Duration{3 * time.Second, 5100 * time.Millisecond} {
			t.Run(erase.String()+"/"+timeout.String(), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					wd := &countdown{}
					wd.kick(timeout)
					s, chip := guarded(t, erase, wd)
					stop := make(chan struct{})
					work := func(step func(n int64) error) {
						for n := int64(0); ; n++ {
							select {
							case <-stop:
								return
							default:
							}
							if err := step(n); err != nil {
								t.Error(err)
								return
							}
						}
					}
					// One goroutine for both: a wait for the driver's mutex would
					// stop the clock of the bubble.
					go work(func(n int64) error {
						if err := s.win.EraseBlock(n % 8 * (64 << 10)); err != nil {
							return err
						}
						_, err := s.win.WriteAt(make([]byte, 4096), (8<<16)+n%128*4096)
						return err
					})
					go work(func(int64) error { _, err := s.cfg.Checksum(0, bootChunk); return err })

					time.Sleep(timeout)
					if chipBusy(t, chip) {
						t.Error("the chip is busy as the watchdog expires")
					}
					if len(chip.Ops()) == 0 {
						t.Error("nothing was written before")
					}

					// The supervisor is back in time after all.
					ops := len(chip.Ops())
					wd.kick(time.Hour)
					time.Sleep(10 * time.Second)
					if len(chip.Ops()) == ops {
						t.Error("the writes did not go on")
					}
					close(stop)
					time.Sleep(10 * time.Second) // the goroutines finish their step
				})
			})
		}
	}
}

func TestReadsGoOnShortlyBeforeTheWatchdogExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wd := &countdown{}
		wd.kick(MinWatchdog / 2)
		s, _ := guarded(t, flashidle.MaxErase, wd)
		start := time.Now()
		if _, err := s.win.ReadAt(make([]byte, 4096), 0); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("the read took %v", took)
		}
	})
}
