// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/control"
	"src.kyanite.computer/cairn/pkg/hostpower"
	"src.kyanite.computer/cairn/pkg/sensor"
)

// rails are the supplies of a host: one that is always there, and one that
// comes and goes with the host.
type rails struct {
	mu            sync.Mutex
	standby, main int32
}

func (r *rails) Read(s control.Sensor) (int32, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s.Name == "STANDBY" {
		return r.standby, nil
	}
	return r.main, nil
}

func (*rails) SetDuty(uint32, int) error { return nil }
func (*rails) Release(uint32) error      { return nil }

func (r *rails) set(main int32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.main = main
}

// supplied is a host whose main rail is the power good input as well.
type supplied struct {
	host
	rails *rails
}

func (s supplied) PowerGood() (bool, error) {
	s.rails.mu.Lock()
	defer s.rails.mu.Unlock()
	return s.rails.main > 0, nil
}

func group() Control {
	limits := sensor.Limits{LowerCritical: 10, LowerWarning: 11}
	return Control{Name: "rails", Sensors: []Sensor{
		{control.Sensor{Name: "STANDBY", Kind: control.ADC, Channel: 1}, limits},
		{control.Sensor{Name: "MAIN", Kind: control.ADC, HostOnly: true}, limits},
	}}
}

// measuring is a platform with sensors.
type measuring struct {
	*platform
	hw  control.Driver
	err error
}

func (m measuring) Measure([]control.Sensor, []control.Fan) (control.Driver, error) {
	return m.hw, m.err
}

// TestPowerEdges switches the host off and on at many points between two
// measurements. The rails follow at once and the state of the host later, and
// none of it is a fault.
func TestPowerEdges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hw := &rails{standby: 12_000, main: 12_000}
		var log bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&log, nil))
		cc := hostpower.DefaultConfig()
		cc.Driver, cc.Log = supplied{rails: hw}, slog.New(slog.DiscardHandler)
		host, err := hostpower.New(cc)
		if err != nil {
			t.Fatal(err)
		}
		c := group()
		if err := c.normalize(measuring{}); err != nil {
			t.Fatal(err)
		}
		m, err := c.monitor(measured(hw), nil, host.Power, logger)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() { _ = host.Run(ctx) })
		wg.Go(func() { _ = m.Run(ctx) })
		defer func() { cancel(); wg.Wait() }()

		expect := func(what string, main sensor.State) {
			t.Helper()
			time.Sleep(10 * time.Second)
			synctest.Wait()
			if rs := m.Readings(); rs[0].State != sensor.OK || rs[1].State != main {
				t.Errorf("%s: %s, %s", what, rs[0], rs[1])
			}
		}
		for i := range 200 {
			phase := time.Duration(i) * 7 * time.Millisecond
			time.Sleep(phase)
			hw.set(0)
			expect("off", sensor.NotJudged)
			time.Sleep(phase)
			hw.set(12_000)
			expect("on", sensor.OK)
		}
		if strings.Contains(log.String(), "level=ERROR") || strings.Contains(log.String(), "level=WARN") {
			t.Errorf("false alarms, the log starts with: %.400s", log.String())
		}
		hw.set(9_000)
		expect("a rail that fails while the host is on", sensor.Critical)
		if n := strings.Count(log.String(), "level=ERROR"); n != 1 {
			t.Errorf("%d errors in the log, want 1", n)
		}
	})
}

// TestInterval reads sensors as often as they ask for, also if that is less
// than the default.
func TestInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := group()
		for i := range c.Sensors {
			c.Sensors[i].Interval = 30 * time.Second
		}
		if err := c.normalize(measuring{}); err != nil {
			t.Fatal(err)
		}
		hw := &counting{rails: rails{standby: 12_000, main: 12_000}}
		m, err := c.monitor(measured(hw), nil, func() bmcdev.PowerState { return bmcdev.PowerOn }, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
		defer cancel()
		_ = m.Run(ctx)
		if want := 4 * len(c.Sensors); hw.reads != want { // At 0, 30, 60 and 90 s.
			t.Errorf("%d readings in 100 s, want %d", hw.reads, want)
		}
	})
}

// counting counts how often it is read.
type counting struct {
	rails
	reads int
}

func (c *counting) Read(s control.Sensor) (int32, error) {
	c.reads++
	return c.rails.Read(s)
}

func TestSensorsOnTheConsole(t *testing.T) {
	p := newPlatform()
	cfg := board(measuring{platform: p, hw: &rails{standby: 12_000}})
	cfg.Control = []Control{group()}
	start(t, cfg)
	eventually(t, "the voltage on the console", func() bool {
		_, _ = io.WriteString(p.keys, "show sensors\r")
		return strings.Contains(p.String(), "12.000 V")
	})
}

func TestBrokenSensorsAreSaid(t *testing.T) {
	cfg := board(measuring{platform: newPlatform(), err: errBroken})
	cfg.Control, cfg.Host = []Control{group()}, Host{Lines: host{}}
	b := start(t, cfg)
	if ps := b.bmc.Status().Problems; len(ps) != 1 || ps[0].Part != partSensors {
		t.Errorf("problems = %v", ps)
	}
	eventually(t, "the reason at the sensor", func() bool {
		r := b.readings()[0]
		return r.State == sensor.Unavailable && r.Err != nil
	})
	eventually(t, "the sensors know that the host is on", func() bool { return hostSupplied(b.measure) == bmcdev.PowerOn })
}

func TestSensorsNeedAPlatform(t *testing.T) {
	cfg := board(newPlatform())
	cfg.Control = []Control{group()}
	if err := cfg.Normalize(); err == nil {
		t.Error("sensors on a platform without any")
	}
}

// warm is a board whose fan turns and whose processor has 50 C.
type warm struct{ rails }

func (*warm) Read(s control.Sensor) (int32, error) {
	if s.Kind == control.Tach {
		return 9_000, nil
	}
	return 50_000, nil
}

// TestFansOnTheConsole goes from the loop over the bus to the console.
func TestFansOnTheConsole(t *testing.T) {
	p := newPlatform()
	cfg := board(measuring{platform: p, hw: &warm{}})
	cfg.Host = Host{Lines: host{}}
	cfg.Control = []Control{{
		Name: "fans",
		Sensors: []Sensor{
			{Sensor: control.Sensor{Name: "CPU", Kind: control.SBTSI, HostOnly: true}},
			{Sensor: control.Sensor{Name: "FAN", Kind: control.Tach, HostOnly: true}},
		},
		Fans: []control.Fan{{
			Name: "FAN", Tach: "FAN", Input: "CPU", MinDuty: 30, Critical: 93_000,
			Curve: []control.Point{{Temperature: 40_000, Duty: 30}, {Temperature: 60_000, Duty: 70}},
		}},
	}}
	start(t, cfg)
	p.typeUntil(t, "show fans", "full speed (starting), the curve asks for 50 %")
	p.typeUntil(t, "show sensors", "9000 rpm")
}

func TestAFanHasTheNameOfItsTachometer(t *testing.T) {
	c := Control{Name: "fans", Sensors: []Sensor{
		{Sensor: control.Sensor{Name: "CPU", Kind: control.SBTSI}}, {Sensor: control.Sensor{Name: "TACH", Kind: control.Tach}},
	}, Fans: []control.Fan{{Name: "FAN", Tach: "TACH", Input: "CPU", MinDuty: 30, Critical: 93_000, Curve: []control.Point{{Duty: 30}}}}}
	if err := c.normalize(measuring{}); !errors.Is(err, ErrConfig) {
		t.Errorf("normalize = %v", err)
	}
}
