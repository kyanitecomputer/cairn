// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package sensor_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/sensor"
)

// board is one sensor and the host it depends on.
type board struct {
	mu    sync.Mutex
	value float64
	err   error
	host  bmcdev.PowerState
}

func (b *board) set(v float64, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.value, b.err = v, err
}

func (b *board) power(p bmcdev.PowerState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.host = p
}

func (b *board) read() (float64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.value, b.err
}

func (b *board) Host() bmcdev.PowerState {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.host
}

var limits = sensor.Limits{LowerCritical: 10, LowerWarning: 11, UpperWarning: 13, UpperCritical: 14, Hysteresis: 0.2}

func (b *board) start(t *testing.T, s sensor.Sensor) (*sensor.Monitor, *bytes.Buffer) {
	t.Helper()
	log := &bytes.Buffer{}
	s.ID, s.Name, s.Unit, s.Read = "v12", "P_12V", sensor.Volts, b.read
	cfg := sensor.DefaultConfig()
	cfg.Sensors, cfg.Host, cfg.Log = []sensor.Sensor{s}, b.Host, slog.New(slog.NewTextHandler(log, nil))
	m, err := sensor.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if r := m.Readings()[0]; r.State != sensor.Unavailable || r.String() != "P_12V unavailable" {
		t.Errorf("before the first measurement: %s", r)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
	})
	synctest.Wait()
	return m, log
}

func TestStates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &board{value: 12}
		m, log := b.start(t, sensor.Sensor{Limits: limits})
		for _, step := range []struct {
			value float64
			err   error
			want  sensor.State
			line  string
		}{
			{12, nil, sensor.OK, ""},
			{11, nil, sensor.OK, ""},
			{10.9, nil, sensor.Warning, "level=WARN msg=\"P_12V 10.900 V: warning\""},
			{11.1, nil, sensor.Warning, ""},
			{11.2, nil, sensor.OK, "level=INFO msg=\"P_12V 11.200 V: ok\""},
			{9.9, nil, sensor.Critical, "level=ERROR"},
			{10.1, nil, sensor.Critical, ""},
			{10.3, nil, sensor.Warning, "level=WARN"},
			{14.1, nil, sensor.Critical, "level=ERROR"},
			{0, errors.New("no answer"), sensor.Unavailable, "level=WARN msg=\"P_12V unavailable: no answer\""},
			{math.NaN(), nil, sensor.Unavailable, ""},
			{12, nil, sensor.OK, "level=INFO"},
		} {
			log.Reset()
			b.set(step.value, step.err)
			time.Sleep(time.Second)
			synctest.Wait()
			r := m.Readings()[0]
			if r.State != step.want || time.Since(r.Time) != 0 {
				t.Errorf("%v: %s, measured %v ago, want %s", step.value, r, time.Since(r.Time), step.want)
			}
			time.Sleep(3 * time.Second)
			synctest.Wait()
			lines := strings.Count(log.String(), "\n")
			if step.line == "" && lines != 0 || step.line != "" && (lines != 1 || !strings.Contains(log.String(), step.line)) {
				t.Errorf("%v: log %q, want %q", step.value, log, step.line)
			}
		}
	})
}

func TestHostOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &board{host: bmcdev.PowerOff}
		m, log := b.start(t, sensor.Sensor{Limits: limits, HostOnly: true})
		state := func() sensor.State {
			synctest.Wait()
			return m.Readings()[0].State
		}
		if got := state(); got != sensor.NotJudged {
			t.Errorf("host off: %s", got)
		}
		time.Sleep(time.Minute + 500*time.Millisecond) // between two measurements
		b.power(bmcdev.PowerOn)
		time.Sleep(2400 * time.Millisecond)
		if got := state(); got != sensor.NotJudged {
			t.Errorf("host on for less than the settle time: %s", got)
		}
		time.Sleep(time.Second)
		if got := state(); got != sensor.Critical {
			t.Errorf("host on without the rail: %s", got)
		}
		b.power(bmcdev.PowerUnknown)
		time.Sleep(time.Second)
		if got := state(); got != sensor.NotJudged {
			t.Errorf("host unknown: %s", got)
		}
		if got := strings.Count(log.String(), "\n"); got != 2 {
			t.Errorf("%d lines, want one for the fault and one for its end: %q", got, log)
		}
	})
}

// TestAsleep has a sensor that answers only while the host has power, and falls
// silent before the monitor knows that the host is off.
func TestAsleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &board{err: errors.New("no answer"), host: bmcdev.PowerOff}
		m, log := b.start(t, sensor.Sensor{Limits: limits, HostOnly: true})
		expect := func(when string, want sensor.State) {
			t.Helper()
			synctest.Wait()
			if r := m.Readings()[0]; r.State != want || want == sensor.Asleep && !errors.Is(r.Err, sensor.ErrAsleep) {
				t.Errorf("%s: %s", when, r)
			}
		}
		expect("host off", sensor.Asleep)
		b.power(bmcdev.PowerOn)
		time.Sleep(1500 * time.Millisecond)
		expect("host on, too early", sensor.Asleep)
		b.set(12, nil)
		time.Sleep(5*time.Second + 450*time.Millisecond)
		expect("host on", sensor.OK)
		b.set(0, errors.New("no answer"))
		time.Sleep(100 * time.Millisecond) // over one measurement
		b.power(bmcdev.PowerOff)
		time.Sleep(3 * time.Second)
		expect("host off again", sensor.Asleep)
		if log.Len() != 0 {
			t.Errorf("nothing is wrong, and the log says %q", log)
		}
		b.power(bmcdev.PowerOn)
		time.Sleep(time.Minute)
		expect("silent while the host is on", sensor.Unavailable)
		if got := strings.Count(log.String(), "level=WARN"); got != 1 {
			t.Errorf("%d warnings: %q", got, log)
		}
	})
}

// TestHostOnlyIsConfirmed gives a sensor of the host a bad value for one
// reading, and then for good.
func TestHostOnlyIsConfirmed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &board{value: 12, host: bmcdev.PowerOn}
		m, log := b.start(t, sensor.Sensor{Limits: limits, HostOnly: true})
		time.Sleep(10*time.Second - 50*time.Millisecond)
		b.set(0, nil)
		time.Sleep(100 * time.Millisecond) // over one measurement
		b.set(12, nil)
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if r := m.Readings()[0]; r.State != sensor.OK || log.Len() != 0 {
			t.Errorf("after one bad reading: %s, log %q", r, log)
		}
		b.set(0, nil)
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		if r := m.Readings()[0]; r.State != sensor.Critical || strings.Count(log.String(), "level=ERROR") != 1 {
			t.Errorf("after a rail failed: %s, log %q", r, log)
		}
	})
}

func TestWithoutLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &board{value: 0.9}
		m, log := b.start(t, sensor.Sensor{})
		if r := m.Readings()[0]; r.State != sensor.NotJudged || r.Text() != "0.900 V" || log.Len() != 0 {
			t.Errorf("%s, log %q", r, log)
		}
	})
}

// TestFlappingSensor has a sensor that fails every other second for an hour.
// Every change is in the log or in a number that it gives.
func TestFlappingSensor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &board{value: 12}
		_, log := b.start(t, sensor.Sensor{Limits: limits})
		const changes = 3600
		time.Sleep(500 * time.Millisecond) // between two measurements
		for i := range changes {
			b.set([]float64{9, 12}[i%2], nil)
			time.Sleep(time.Second)
		}
		time.Sleep(20 * time.Minute)
		synctest.Wait()
		lines := strings.Count(log.String(), "\n")
		if lines > 8+5 {
			t.Errorf("%d lines", lines)
		}
		total := 0
		for line := range strings.Lines(log.String()) {
			m := regexp.MustCompile(`after (\d+) more changes`).FindStringSubmatch(line)
			if m == nil {
				total++
				continue
			}
			n, err := strconv.Atoi(m[1])
			if err != nil {
				t.Fatal(err)
			}
			total += n
		}
		if total < changes || total > changes+lines {
			t.Errorf("the log tells of %d changes, want %d", total, changes)
		}
		if !strings.HasSuffix(strings.TrimSpace(log.String()), "component=sensor") || !strings.Contains(log.String(), "12.000 V: ok, after") {
			t.Errorf("the end of the log does not tell the last state: %q", log)
		}
	})
}

func TestConfig(t *testing.T) {
	read := func() (float64, error) { return 0, nil }
	host := func() bmcdev.PowerState { return bmcdev.PowerOn }
	for name, cfg := range map[string]sensor.Config{
		"no sensors": {Host: host},
		"no host":    {Sensors: []sensor.Sensor{{ID: "a", Read: read}}},
		"no reader":  {Host: host, Sensors: []sensor.Sensor{{ID: "a"}}},
		"same ID":    {Host: host, Sensors: []sensor.Sensor{{ID: "a", Read: read}, {ID: "a", Read: read}}},
	} {
		if _, err := sensor.New(cfg); !errors.Is(err, sensor.ErrConfig) {
			t.Errorf("%s: %v, want ErrConfig", name, err)
		}
	}
}
