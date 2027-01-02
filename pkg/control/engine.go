// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package control

import (
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// The rules of the loop. The firmware of the auxiliary cores has the same.
const (
	maxAge        = 5 * time.Second  // of a temperature or a speed
	hostSettle    = 10 * time.Second // from power on until a fan is taken over
	stallTime     = 5 * time.Second  // that a fan may stand still
	recovery      = 30 * time.Second // without a fault until a fan is taken over again
	slowDown      = 5                // percent per second at most, up it goes at once
	minPlausible  = 1_000            // thousandths of a degree
	maxPlausible  = 120_000
	fullSpeedDuty = 100
)

// Driver reads the sensors and drives the fans. Release may be called while
// another call hangs. Every call has to return in the end: one that never does
// keeps the loop from ending, although the fans are released by then.
type Driver interface {
	// Read returns the raw value of s.
	Read(s Sensor) (int32, error)
	// SetDuty drives a PWM output with a duty in percent.
	SetDuty(pwm uint32, percent int) error
	// Release lets go of a PWM output, so that its fan runs at full speed. It
	// is called again if it fails.
	Release(pwm uint32) error
}

// Holder is a [Driver] that may not drive its fans, for a board on which that was
// not tried yet. The loop then only says what the curves ask for.
type Holder interface{ Held() bool }

// engine decides what the fans do. It has no clock of its own.
type engine struct {
	cfg *Config
	hw  Driver

	hostOn   bool
	hostTime time.Time // when hostOn became true

	// tripped says that a step took so long that somebody else released the
	// fans.
	tripped atomic.Bool

	mu      sync.Mutex // guards what Readings and Fans return
	sensors []sensorState
	fans    []fanState
}

type sensorState struct {
	Reading
	good Reading // the last one without an error, for the fans
	due  time.Time
}

type fanState struct {
	FanStatus
	letGo       bool // Release has succeeded since the last SetDuty
	tach, input int
	turned      time.Time // when it last turned, or got power
	fine        time.Time // when it can be taken over again
	lastFault   Reason
	slowed      time.Time // when it last got slower
}

func newEngine(cfg *Config, hw Driver) *engine {
	e := &engine{cfg: cfg, hw: hw}
	for _, s := range cfg.Sensors {
		e.sensors = append(e.sensors, sensorState{Reading: Reading{Name: s.Name, Err: ErrNotRead}, good: Reading{Err: ErrNotRead}})
	}
	for _, f := range cfg.Fans {
		e.fans = append(e.fans, fanState{tach: cfg.sensor(f.Tach), input: cfg.sensor(f.Input)})
	}
	e.reset()
	return e
}

// reset forgets what the fans did. They are released.
func (e *engine) reset() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hostOn = false
	for i, f := range e.fans {
		e.fans[i] = fanState{
			FanStatus: FanStatus{Name: e.cfg.Fans[i].Name, Duty: fullSpeedDuty, Reason: Starting},
			tach:      f.tach, input: f.input,
		}
	}
}

// step reads the sensors that are due and sets the fans.
func (e *engine) step(clock func() time.Time, hostOn bool) {
	tripped := e.tripped.Swap(false)
	if hostOn && !e.hostOn {
		e.hostTime = clock()
	}
	e.hostOn = hostOn
	for i := range e.sensors {
		e.read(i, clock)
	}
	for i := range e.fans {
		e.drive(i, clock, tripped)
	}
}

func (e *engine) read(i int, clock func() time.Time) {
	s, desc := &e.sensors[i], e.cfg.Sensors[i]
	r := Reading{Name: desc.Name, Err: ErrNotRead}
	switch now := clock(); {
	case desc.HostOnly && !e.hostOn:
		s.due, s.good = time.Time{}, r
	case now.Before(s.due):
		return
	default:
		s.due = now.Add(desc.Interval)
		var raw int32
		raw, r.Err = e.hw.Read(desc)
		r.Value, r.Time = desc.Scale(raw), clock()
		if r.Err == nil {
			s.good = r
		}
	}
	e.mu.Lock()
	s.Reading = r
	e.mu.Unlock()
}

// Scale turns a raw value into thousandths of the unit. The sensor has to be
// normalized.
func (s Sensor) Scale(raw int32) int32 {
	v := int64(raw)*int64(s.Multiplier)/int64(s.Divisor) + int64(s.Offset)
	return int32(min(max(v, -1<<31), 1<<31-1))
}

// drive decides about one fan.
func (e *engine) drive(i int, clock func() time.Time, tripped bool) {
	f, desc, now := &e.fans[i], e.cfg.Fans[i], clock()
	e.mu.Lock()
	last := f.FanStatus
	e.mu.Unlock()
	tach, input := e.sensors[f.tach].good, e.sensors[f.input].good
	next := FanStatus{Name: desc.Name, Duty: fullSpeedDuty}
	if tach.Err == nil {
		next.RPM = int(tach.Value / 1000)
	}
	next.Reason = e.judge(f, desc, last.Reason, now)
	if e.hostOn && usable(input, now) && input.Value >= minPlausible && input.Value <= maxPlausible {
		next.Curve = max(desc.Duty(input.Value), desc.MinDuty)
	}
	if tripped || e.tripped.Load() {
		next.Reason = Hardware
	}
	if next.Reason.Fault() {
		f.fine, f.lastFault = now.Add(recovery), next.Reason
	} else if next.Reason == 0 && now.Before(f.fine) {
		next.Reason = f.lastFault
	}
	if h, ok := e.hw.(Holder); ok && next.Reason == 0 && h.Held() {
		next.Reason = Held
	}
	if next.Reason == 0 {
		next.Duty = f.towards(next.Curve, last.Duty, now)
		if next.Duty != last.Duty || f.letGo {
			f.letGo = false
			err := e.hw.SetDuty(desc.PWM, next.Duty)
			if err != nil {
				e.cfg.Log.Error("fan: cannot set the PWM", "fan", desc.Name, "err", err)
			}
			// If it hung, the fan was released before it got its duty.
			if err != nil || e.tripped.Load() {
				next.Duty, next.Reason = fullSpeedDuty, Hardware
				f.fine, f.lastFault = clock().Add(recovery), Hardware
			}
		}
	}
	if next.Reason != 0 && (!f.letGo || tripped) {
		if err := e.hw.Release(desc.PWM); err != nil {
			e.cfg.Log.Error("fan: cannot release the PWM", "fan", desc.Name, "err", err)
			next.Duty = last.Duty
		} else {
			f.letGo = true
		}
	}
	if next.Reason != last.Reason {
		logFan(e.cfg.Log, next, input)
	}
	e.mu.Lock()
	// A release since then has set the status already.
	if next.Reason != 0 || !e.tripped.Load() {
		f.FanStatus = next
	}
	e.mu.Unlock()
}

// judge returns why the fan has to be released, 0 if it can follow its curve.
// last is why it is released now.
func (e *engine) judge(f *fanState, desc Fan, last Reason, now time.Time) Reason {
	tach, input := e.sensors[f.tach].good, e.sensors[f.input].good
	if !e.hostOn {
		return HostOff
	}
	if f.turned.Before(e.hostTime) {
		f.turned = e.hostTime
	}
	if tach.Err == nil && tach.Value > 0 {
		f.turned = now
	}
	switch {
	case usable(input, now) && input.Value >= desc.Critical && input.Value <= maxPlausible:
		return TooHot
	case now.Sub(e.hostTime) < hostSettle:
		return Starting
	case !usable(tach, now), !usable(input, now), input.Value < minPlausible, input.Value > maxPlausible:
		return NoInput
	case now.Sub(f.turned) >= stallTime:
		return Stalled
	case last != 0 && tach.Value <= 0:
		return Starting // it has to be seen turning first
	}
	return 0
}

// usable reports whether a fan can go by r.
func usable(r Reading, now time.Time) bool { return r.Err == nil && now.Sub(r.Time) <= maxAge }

// towards returns the next duty on the way from last to target.
func (f *fanState) towards(target, last int, now time.Time) int {
	switch {
	case target >= last:
		return target
	case now.Sub(f.slowed) < time.Second:
		return last
	}
	f.slowed = now
	return max(target, last-slowDown)
}

// Duty returns what the curve says about a temperature, rounded up.
func (f Fan) Duty(t int32) int {
	i := slices.IndexFunc(f.Curve, func(p Point) bool { return t <= p.Temperature })
	switch i {
	case -1:
		return f.Curve[len(f.Curve)-1].Duty
	case 0:
		return f.Curve[0].Duty
	}
	a, b := f.Curve[i-1], f.Curve[i]
	width := int64(b.Temperature) - int64(a.Temperature)
	rise := (int64(t)-int64(a.Temperature))*int64(b.Duty-a.Duty) + width - 1
	return a.Duty + int(rise/width)
}

// release lets go of all fans. It can run next to a step that hangs.
func (e *engine) release(why Reason) error {
	var errs []error
	for i, f := range e.cfg.Fans {
		err := e.hw.Release(f.PWM)
		errs = append(errs, err)
		if err == nil {
			e.mu.Lock()
			e.fans[i].Duty, e.fans[i].Reason = fullSpeedDuty, why
			e.mu.Unlock()
		}
	}
	return errors.Join(errs...)
}

func (e *engine) readings() []Reading {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Reading, len(e.sensors))
	for i := range e.sensors {
		out[i] = e.sensors[i].Reading
	}
	return out
}

func (e *engine) fanStatus() []FanStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]FanStatus, len(e.fans))
	for i := range e.fans {
		out[i] = e.fans[i].FanStatus
	}
	return out
}
