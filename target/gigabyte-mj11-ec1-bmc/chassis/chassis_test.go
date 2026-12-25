// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package chassis

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
)

type fakePin struct {
	mu   sync.Mutex
	high bool
	err  error
}

func (p *fakePin) IsHigh() (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.high, p.err
}

func (p *fakePin) set(high bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.high, p.err = high, err
}

func start(t *testing.T, pin *fakePin) (*Driver, *bytes.Buffer) {
	t.Helper()
	log := &bytes.Buffer{}
	cfg := DefaultConfig()
	cfg.Model, cfg.PowerGood, cfg.Log = "test", pin, slog.New(slog.NewTextHandler(log, nil))
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
	})
	return d, log
}

func TestNewReadsTheState(t *testing.T) {
	tests := []struct {
		name string
		pin  fakePin
		want bmcdev.PowerState
	}{
		{"off", fakePin{}, bmcdev.PowerOff},
		{"on", fakePin{high: true}, bmcdev.PowerOn},
		{"unreadable", fakePin{high: true, err: errors.New("no pin")}, bmcdev.PowerUnknown},
	}
	for i := range tests {
		tt := &tests[i]
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				if d, _ := start(t, &tt.pin); d.Power() != tt.want {
					t.Errorf("Power = %s, want %s", d.Power(), tt.want)
				}
			})
		})
	}
}

// TestNewDoesNotSleep keeps a sleep out of the boot, where nothing serves the
// interrupts that end it.
func TestNewDoesNotSleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.PowerGood = &fakePin{}
		began := time.Now()
		if _, err := New(cfg); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(began); took != 0 {
			t.Errorf("New slept for %v", took)
		}
	})
}

// TestRunCorrectsNew has New read a level that is gone at the next look.
func TestRunCorrectsNew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pin := &fakePin{high: true}
		d, _ := start(t, pin)
		pin.set(false, nil)
		time.Sleep(defaultPoll + defaultSettle)
		synctest.Wait()
		if d.Power() != bmcdev.PowerOff {
			t.Errorf("Power = %s, want off", d.Power())
		}
	})
}

// TestRunCountsAFlappingPin has a pin that changes for an hour, too slowly to
// be a glitch. Every change is in the log or in the number that it gives.
func TestRunCountsAFlappingPin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pin := &fakePin{}
		d, log := start(t, pin)
		const flips = 7201
		for i := range flips {
			pin.set(i%2 == 0, nil)
			time.Sleep(500 * time.Millisecond)
		}
		synctest.Wait()
		if d.Power() != bmcdev.PowerOn {
			t.Errorf("Power = %s, want on", d.Power())
		}
		time.Sleep(logEvery)
		synctest.Wait()
		lines := strings.Count(log.String(), "\n")
		if want := logBurst + 5; lines > want {
			t.Errorf("%d lines, want at most %d", lines, want)
		}
		total := strings.Count(log.String(), "from=")
		for _, m := range regexp.MustCompile(`changed (\d+) more times`).FindAllStringSubmatch(log.String(), -1) {
			n, err := strconv.Atoi(m[1])
			if err != nil {
				t.Fatal(err)
			}
			total += n
		}
		if total != flips {
			t.Errorf("the log tells of %d changes, want %d", total, flips)
		}
	})
}

func TestNewWithoutAPin(t *testing.T) {
	if _, err := New(DefaultConfig()); !errors.Is(err, ErrConfig) {
		t.Errorf("New = %v, want ErrConfig", err)
	}
}

func TestRunFollowsThePin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pin := &fakePin{}
		d, log := start(t, pin)
		for _, step := range []struct {
			high bool
			err  error
			want bmcdev.PowerState
			line string
		}{
			{true, nil, bmcdev.PowerOn, "from=off to=on"},
			{false, nil, bmcdev.PowerOff, "from=on to=off"},
			{false, errors.New("no pin"), bmcdev.PowerUnknown, "from=off to=unknown"},
			{true, nil, bmcdev.PowerOn, "from=unknown to=on"},
		} {
			log.Reset()
			pin.set(step.high, step.err)
			time.Sleep(defaultPoll + defaultSettle)
			synctest.Wait()
			if d.Power() != step.want {
				t.Errorf("Power = %s, want %s", d.Power(), step.want)
			}
			time.Sleep(time.Minute)
			synctest.Wait()
			if got := log.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, step.line) {
				t.Errorf("log %q, want one line with %q", got, step.line)
			}
		}
	})
}

// TestRunIgnoresAGlitch flips the pin just before a poll and back before the
// second look.
func TestRunIgnoresAGlitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pin := &fakePin{high: true}
		d, log := start(t, pin)
		synctest.Wait()
		time.Sleep(defaultPoll - time.Millisecond)
		pin.set(false, nil)
		time.Sleep(defaultSettle / 2)
		pin.set(true, nil)
		time.Sleep(time.Second)
		synctest.Wait()
		if d.Power() != bmcdev.PowerOn || log.Len() != 0 {
			t.Errorf("Power = %s, log %q", d.Power(), log)
		}
	})
}

func TestSetPowerIsRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _ := start(t, &fakePin{})
		for _, on := range []bool{true, false} {
			if err := d.SetPower(on); !errors.Is(err, bmcdev.ErrPowerUnsupported) {
				t.Errorf("SetPower(%v) = %v, want ErrPowerUnsupported", on, err)
			}
		}
		if d.Power() != bmcdev.PowerOff {
			t.Errorf("Power = %s, want off", d.Power())
		}
	})
}
