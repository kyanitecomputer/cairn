// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package control reads the sensors of a board and drives its fans by them.
//
// The loop runs on the main core with [Local], or on an auxiliary core with
// [Remote]. The board is described once, in a [Config], whichever it is.
//
// A fan is either released, which is full speed, or it follows its curve. It
// is released from the start, and again after every fault. It only follows its
// curve while the host has power, the fan turns, and the temperature is known,
// recent and below the critical one.
package control

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	schemav1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

var (
	// ErrConfig reports an unusable [Config].
	ErrConfig = errors.New("control: invalid config")
	// ErrNotRead is the error of a sensor without a reading.
	ErrNotRead = errors.New("control: not read")
)

// Kind is how a sensor is read.
type Kind uint8

// The kinds of sensors. TMP75, SBTSI and PECI measure temperatures.
const (
	ADC   = Kind(schemav1.ControlSensorKind_CONTROL_SENSOR_KIND_ADC)
	Tach  = Kind(schemav1.ControlSensorKind_CONTROL_SENSOR_KIND_TACH)
	TMP75 = Kind(schemav1.ControlSensorKind_CONTROL_SENSOR_KIND_TMP75)
	SBTSI = Kind(schemav1.ControlSensorKind_CONTROL_SENSOR_KIND_SBTSI)
	PECI  = Kind(schemav1.ControlSensorKind_CONTROL_SENSOR_KIND_PECI)
)

// Sensor describes a sensor.
type Sensor struct {
	Name string
	Kind Kind
	// Bus and Address are those on I2C, Address alone the one on PECI.
	Bus, Address uint32
	// Channel is the one of the ADC or the tachometer.
	Channel uint32
	// The value in thousandths of the unit is raw * Multiplier / Divisor +
	// Offset. The raw value of a temperature is in thousandths of a degree,
	// that of a tachometer in turns per minute. The default is 1000 / 1 for
	// a tachometer and 1 / 1 for all others.
	Multiplier int32
	Divisor    uint32
	Offset     int32
	// Interval is the time between two readings. The default is a second.
	Interval time.Duration
	// HostOnly says that the sensor means nothing while the host is off. It
	// is not read then.
	HostOnly bool
}

// Fan describes a fan.
type Fan struct {
	Name string
	// PWM is the output that drives it.
	PWM uint32
	// Tach is the name of the sensor that measures its speed, Input that of
	// the temperature it follows.
	Tach, Input string
	// Curve is what the fan does by the temperature, with rising
	// temperatures. Between two points it is a straight line, and outside of
	// them the duty stays that of the last one.
	Curve []Point
	// MinDuty is the lowest duty in percent, whatever the curve says.
	MinDuty int
	// Critical is the temperature in thousandths of a degree from which on
	// the fan is released.
	Critical int32
}

// Point is a point of a curve.
type Point struct {
	Temperature int32 // in thousandths of a degree
	Duty        int   // in percent
}

// Reading is the last value of a sensor.
type Reading struct {
	Name string
	// Value is in thousandths of the unit. It means nothing if Err is set.
	Value int32
	Time  time.Time
	Err   error
}

// Reason is why a fan is released.
type Reason uint8

// The reasons. The zero value is that of a fan that is not released.
const (
	// Starting is a fan that was not taken over yet.
	Starting = Reason(schemav1.ControlReleaseReason_CONTROL_RELEASE_REASON_START)
	// HostOff is a fan of a host without power.
	HostOff = Reason(schemav1.ControlReleaseReason_CONTROL_RELEASE_REASON_HOST_OFF)
	// NoInput is a temperature or a speed that is missing, too old or not
	// plausible.
	NoInput = Reason(schemav1.ControlReleaseReason_CONTROL_RELEASE_REASON_NO_INPUT)
	// TooHot is a temperature beyond the critical one.
	TooHot = Reason(schemav1.ControlReleaseReason_CONTROL_RELEASE_REASON_CRITICAL)
	// Stalled is a fan that stands still.
	Stalled = Reason(schemav1.ControlReleaseReason_CONTROL_RELEASE_REASON_STALLED)
	// Hardware is a PWM that could not be set, or a loop that hung.
	Hardware = Reason(schemav1.ControlReleaseReason_CONTROL_RELEASE_REASON_HARDWARE)
	// Held is a fan that the loop may not drive, see [Holder].
	Held = Reason(schemav1.ControlReleaseReason_CONTROL_RELEASE_REASON_HELD)
)

// String returns the reason for people.
func (r Reason) String() string {
	switch r {
	case 0:
		return "controlled"
	case Starting:
		return "starting"
	case HostOff:
		return "host off"
	case NoInput:
		return "no temperature or speed"
	case TooHot:
		return "critical temperature"
	case Stalled:
		return "fan stands still"
	case Hardware:
		return "hardware fault"
	case Held:
		return "not driven by this firmware"
	}
	return "unknown"
}

// Fault is whether something is wrong. The fan then has to be fine for a while
// before it is taken over again.
func (r Reason) Fault() bool { return r != 0 && r != Starting && r != HostOff && r != Held }

// FanStatus is what a fan does.
type FanStatus struct {
	Name string
	// Duty is what the PWM is set to in percent, 100 for a released fan.
	Duty int
	RPM  int
	// Curve is the duty that the temperature asks for, 0 if that is not known.
	// The duty comes down to it slowly.
	Curve int
	// Reason is why the fan is released, 0 if it follows its curve.
	Reason Reason
}

// Loop is a control loop, wherever it runs.
type Loop interface {
	// Run runs the loop until ctx ends.
	Run(ctx context.Context) error
	// Readings returns the last value of every sensor.
	Readings() []Reading
	// Fans returns the status of every fan.
	Fans() []FanStatus
}

// Config describes the sensors and fans of a board.
type Config struct {
	Sensors []Sensor
	Fans    []Fan
	// HostOn reports whether the host has power.
	HostOn func() bool
	// Log receives what happens to the fans and to an auxiliary core. The
	// default is the default logger.
	Log *slog.Logger
}

// The most sensors, fans and points of a curve that a loop can have.
const (
	maxSensors = 64
	maxFans    = 16
	maxPoints  = 16
)

// Normalize fills defaults and reports whether the configuration is usable.
func (c *Config) Normalize() error {
	if c.HostOn == nil {
		return fmt.Errorf("%w: no HostOn", ErrConfig)
	}
	if len(c.Sensors) == 0 || len(c.Sensors) > maxSensors || len(c.Fans) > maxFans {
		return fmt.Errorf("%w: %d sensors and %d fans", ErrConfig, len(c.Sensors), len(c.Fans))
	}
	names := map[string]bool{}
	for i := range c.Sensors {
		s := &c.Sensors[i]
		if s.Name == "" || names[s.Name] {
			return fmt.Errorf("%w: sensor name %q", ErrConfig, s.Name)
		}
		names[s.Name] = true
		if s.Kind < ADC || s.Kind > PECI {
			return fmt.Errorf("%w: %s: kind %d", ErrConfig, s.Name, s.Kind)
		}
		if s.Multiplier == 0 {
			s.Multiplier = 1
			if s.Kind == Tach {
				s.Multiplier = 1000
			}
		}
		if s.Divisor == 0 {
			s.Divisor = 1
		}
		if s.Interval == 0 {
			s.Interval = time.Second
		}
		if s.Interval < 100*time.Millisecond || s.Interval > time.Minute {
			return fmt.Errorf("%w: %s: interval %v", ErrConfig, s.Name, s.Interval)
		}
	}
	names, pwms := map[string]bool{}, map[uint32]bool{}
	for _, f := range c.Fans {
		if f.Name == "" || names[f.Name] || pwms[f.PWM] {
			return fmt.Errorf("%w: fan name %q or its PWM %d", ErrConfig, f.Name, f.PWM)
		}
		names[f.Name], pwms[f.PWM] = true, true
		if err := c.checkFan(f); err != nil {
			return fmt.Errorf("%w: %s: %w", ErrConfig, f.Name, err)
		}
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	return nil
}

func (c *Config) checkFan(f Fan) error {
	tach, input := c.sensor(f.Tach), c.sensor(f.Input)
	if tach < 0 || c.Sensors[tach].Kind != Tach {
		return fmt.Errorf("no tachometer %q", f.Tach)
	}
	if input < 0 || c.Sensors[input].Kind < TMP75 {
		return fmt.Errorf("no temperature %q", f.Input)
	}
	for _, i := range []int{tach, input} {
		if c.Sensors[i].Interval > maxAge/2 {
			return fmt.Errorf("%s is read too rarely", c.Sensors[i].Name)
		}
	}
	if f.MinDuty < 1 || f.MinDuty > 100 {
		return fmt.Errorf("lowest duty %d", f.MinDuty)
	}
	if f.Critical <= minPlausible || f.Critical > maxPlausible {
		return fmt.Errorf("critical temperature %d", f.Critical)
	}
	if len(f.Curve) == 0 || len(f.Curve) > maxPoints {
		return fmt.Errorf("%d points", len(f.Curve))
	}
	for i, p := range f.Curve {
		if p.Duty < 0 || p.Duty > 100 {
			return fmt.Errorf("duty %d", p.Duty)
		}
		if i > 0 && (p.Temperature <= f.Curve[i-1].Temperature || p.Duty < f.Curve[i-1].Duty) {
			return fmt.Errorf("point %d does not rise", i)
		}
	}
	return nil
}

// sensor returns the index of a sensor, -1 if there is none with the name.
func (c *Config) sensor(name string) int {
	for i, s := range c.Sensors {
		if s.Name == name {
			return i
		}
	}
	return -1
}
