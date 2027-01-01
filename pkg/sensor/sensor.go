// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package sensor watches the measurements of a board, such as supply rails and
// fans, and judges them by their limits. It knows no hardware: a target says
// how each value is read.
package sensor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/core/telemetry/keys"
)

const (
	defaultInterval = time.Second
	defaultSettle   = 2 * time.Second
	defaultConfirm  = 200 * time.Millisecond

	// logBurst changes of one sensor are logged one by one. After that they
	// are counted, and logEvery apart one record tells how many there were.
	logBurst = 8
	logEvery = 15 * time.Minute
)

var (
	// ErrConfig reports an unusable [Config].
	ErrConfig = errors.New("sensor: invalid config")
	// ErrAsleep is why a sensor is [Asleep].
	ErrAsleep = errors.New("the host is off or starting")
)

// Unit is what a sensor measures in.
type Unit string

// The units of the sensors.
const (
	Volts   Unit = "V"
	RPM     Unit = "rpm"
	Celsius Unit = "C"
)

// State is the judgement on a reading.
type State uint8

const (
	// Unavailable is a sensor that was not read yet or cannot be read. Its
	// value means nothing.
	Unavailable State = iota
	// Asleep is a sensor of the host that cannot be read while the host is off
	// or has just started. Nothing is wrong with it.
	Asleep
	// NotJudged is a value without a verdict: the sensor has no limits, or
	// they hold only while the host has power.
	NotJudged
	// OK is a value within the limits.
	OK
	// Warning is a value beyond a warning limit.
	Warning
	// Critical is a value beyond a critical limit.
	Critical
)

// String returns the state in lower case.
func (s State) String() string {
	switch s {
	case Asleep:
		return "asleep"
	case NotJudged:
		return "not judged"
	case OK:
		return "ok"
	case Warning:
		return "warning"
	case Critical:
		return "critical"
	}
	return "unavailable"
}

// Limits are the values a reading may reach without being judged worse. A
// limit of zero is none.
type Limits struct {
	LowerCritical, LowerWarning, UpperWarning, UpperCritical float64
	// Hysteresis is how far a value has to come back inside a limit until
	// the state gets better.
	Hysteresis float64
}

// judge returns the state of v, which was judged as was before.
func (l Limits) judge(v float64, was State) State {
	h := l.Hysteresis
	beyond := func(lower, upper float64, already bool) bool {
		var back float64
		if already {
			back = h
		}
		return lower != 0 && v < lower+back || upper != 0 && v > upper-back
	}
	switch {
	case l == Limits{}:
		return NotJudged
	case beyond(l.LowerCritical, l.UpperCritical, was == Critical):
		return Critical
	case beyond(l.LowerWarning, l.UpperWarning, was == Critical || was == Warning):
		return Warning
	}
	return OK
}

// Sensor is one measurement of the board.
type Sensor struct {
	// ID names the sensor in an address, in letters, digits and
	// underscores.
	ID string
	// Name is the name for people, as on the board.
	Name string
	// Unit is the unit of the value and the limits.
	Unit   Unit
	Limits Limits
	// HostOnly says that the limits hold only while the host has power.
	HostOnly bool
	// Read measures the value. It may take time and is never called twice
	// at once.
	Read func() (float64, error)
}

// Reading is the last value of a sensor.
type Reading struct {
	Sensor *Sensor
	State  State
	// Value is what was measured at Time. It is meaningless while the
	// sensor is [Unavailable] or [Asleep].
	Value float64
	Time  time.Time
	// Err is why it is.
	Err error
}

// Config configures a [Monitor].
type Config struct {
	Sensors []Sensor
	// Host reports whether the host has power, for the sensors that need it.
	Host func() bmcdev.PowerState
	// Interval is the pause between two rounds of measurements.
	Interval time.Duration
	// Settle is how long after the host got power nothing is judged that
	// depends on it.
	Settle time.Duration
	// Confirm is how long after a reading that is worse than the last one, or
	// that failed, a sensor of the host is read again, and only the second
	// reading counts.
	// The rails fall before Host tells that the host is off, so it has to be
	// longer than Host lags behind.
	Confirm time.Duration
	// Log receives the changes of the states. The default is the default
	// logger.
	Log *slog.Logger
}

// DefaultConfig returns the times. The sensors and the host have to be set.
func DefaultConfig() Config {
	return Config{Interval: defaultInterval, Settle: defaultSettle, Confirm: defaultConfirm}
}

// Normalize fills defaults and reports whether the configuration is usable.
func (c *Config) Normalize() error {
	if c.Interval <= 0 {
		c.Interval = defaultInterval
	}
	if c.Settle <= 0 {
		c.Settle = defaultSettle
	}
	if c.Confirm <= 0 {
		c.Confirm = defaultConfirm
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	if len(c.Sensors) == 0 || c.Host == nil {
		return fmt.Errorf("%w: no sensors or no host", ErrConfig)
	}
	seen := make(map[string]bool, len(c.Sensors))
	for _, s := range c.Sensors {
		if s.ID == "" || s.Read == nil || seen[s.ID] {
			return fmt.Errorf("%w: sensor %q", ErrConfig, s.ID)
		}
		seen[s.ID] = true
	}
	return nil
}

// Monitor measures its sensors one after another. A slow one holds up the
// others, so it belongs into a monitor of its own.
type Monitor struct {
	cfg  Config
	logs []changeLog

	mu       sync.Mutex
	readings []Reading
}

// New returns a monitor whose sensors are unavailable until [Monitor.Run]
// runs. It reads none.
func New(cfg Config) (*Monitor, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	m := &Monitor{cfg: cfg, logs: make([]changeLog, len(cfg.Sensors)), readings: make([]Reading, len(cfg.Sensors))}
	for i := range cfg.Sensors {
		m.readings[i].Sensor = &cfg.Sensors[i]
	}
	return m, nil
}

// Readings returns the last reading of each sensor, in their order.
func (m *Monitor) Readings() []Reading {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Reading(nil), m.readings...)
}

// Run measures until ctx ends.
func (m *Monitor) Run(ctx context.Context) error {
	t := time.NewTimer(0)
	defer t.Stop()
	var on time.Time
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
		for i := range m.cfg.Sensors {
			m.measure(ctx, i, &on)
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		t.Reset(m.cfg.Interval)
	}
}

// measure reads sensor i. on is since when the host has power, as far as the
// monitor has seen, and the zero time while it has none.
func (m *Monitor) measure(ctx context.Context, i int, on *time.Time) {
	was := m.reading(i)
	now := m.read(i, was.State, on)
	worse := now.State > was.State && now.State >= Warning || now.State == Unavailable && was.State != Unavailable
	if now.Sensor.HostOnly && worse {
		select {
		case <-ctx.Done():
			return
		case <-time.After(m.cfg.Confirm):
		}
		now = m.read(i, was.State, on)
	}
	m.mu.Lock()
	m.readings[i] = now
	m.mu.Unlock()
	m.logs[i].update(ctx, m.cfg.Log, was, now)
}

func (m *Monitor) reading(i int) Reading {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.readings[i]
}

// read takes a reading of sensor i, whose state was was.
func (m *Monitor) read(i int, was State, on *time.Time) Reading {
	s := &m.cfg.Sensors[i]
	settled := m.settled(on)
	v, err := s.Read()
	if err == nil && (math.IsNaN(v) || math.IsInf(v, 0)) {
		err = fmt.Errorf("sensor: value %v", v)
	}
	// A host that was switched while the sensor was read spoils the value.
	settled = m.settled(on) && settled

	r := Reading{Sensor: s, Value: v, Time: time.Now(), Err: err}
	switch {
	case err != nil && s.HostOnly && !settled:
		r.State, r.Err = Asleep, ErrAsleep
	case err != nil:
		r.State = Unavailable
	case s.HostOnly && !settled:
		r.State = NotJudged
	default:
		r.State = s.Limits.judge(v, was)
	}
	return r
}

func (m *Monitor) settled(on *time.Time) bool {
	if m.cfg.Host() != bmcdev.PowerOn {
		*on = time.Time{}
		return false
	}
	if on.IsZero() {
		*on = time.Now()
	}
	return time.Since(*on) >= m.cfg.Settle
}

// changeLog logs the changes of one sensor between good and bad, within
// logBurst and logEvery.
type changeLog struct {
	bad     State // the last one that was reported or counted, OK for none
	paid    time.Time
	counted int
}

func (l *changeLog) update(ctx context.Context, log *slog.Logger, was, now Reading) {
	if l.bad == Unavailable && was.Time.IsZero() {
		l.bad = OK
	}
	to := now.State
	if to == NotJudged || to == Asleep {
		to = OK
	}
	changed := to != l.bad
	l.bad = to
	if changed && (l.counted > 0 || !l.pay()) {
		l.counted++
		return
	}
	if !changed && (l.counted == 0 || !l.pay()) {
		return
	}
	level := slog.LevelInfo
	switch to {
	case Critical:
		level = slog.LevelError
	case Warning, Unavailable:
		level = slog.LevelWarn
	}
	msg := now.String()
	if l.counted > 0 {
		msg += fmt.Sprintf(", after %d more changes", l.counted)
		l.counted = 0
	}
	log.LogAttrs(ctx, level, msg, slog.String(keys.Component, "sensor"))
}

func (l *changeLog) pay() bool {
	now := time.Now()
	if l.paid.Before(now) {
		l.paid = now
	}
	if l.paid.Sub(now) > (logBurst-1)*logEvery {
		return false
	}
	l.paid = l.paid.Add(logEvery)
	return true
}

// String returns the name, the value and the state.
func (r Reading) String() string {
	if r.State == Unavailable || r.State == Asleep {
		if r.Err == nil {
			return r.Sensor.Name + " " + r.State.String()
		}
		return fmt.Sprintf("%s %s: %v", r.Sensor.Name, r.State, r.Err)
	}
	return fmt.Sprintf("%s %s: %s", r.Sensor.Name, r.Text(), r.State)
}

// Text returns the value with its unit.
func (r Reading) Text() string {
	digits := 0
	if r.Sensor.Unit == Volts {
		digits = 3
	}
	return fmt.Sprintf("%.*f %s", digits, r.Value, r.Sensor.Unit)
}
