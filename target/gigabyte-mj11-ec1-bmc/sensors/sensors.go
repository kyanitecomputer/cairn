// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package sensors lists what the MJ11-EC1 BMC measures: the supply rails on
// the ADC and the CPU fan. The scales and limits are those of the vendor's
// sensor records.
package sensors

import (
	"context"
	"fmt"
	"log/slog"

	"src.kyanite.computer/aspeed-go/hal/adc"
	"src.kyanite.computer/aspeed-go/hal/pwmtach"
	haladc "src.kyanite.computer/embedded-go-hal/adc"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/sensor"
	"src.kyanite.computer/core/telemetry/keys"
)

const (
	cpuFanTach = 0 // tachometer input

	fanWarning  = 300
	fanCritical = 150

	// The vendor's hysteresis: three steps of an 8 bit sensor record.
	hysteresisSteps = 3 * 4
	perVolt         = 1000
)

// rail is a supply on an ADC channel.
type rail struct {
	channel int
	name    string
	// step is the voltage of the rail for one step of the ADC, in mV.
	step   float64
	limits sensor.Limits // without the hysteresis
	// standby says that the rail is there without the host.
	standby bool
}

func core() sensor.Limits {
	return sensor.Limits{LowerCritical: 0.40, LowerWarning: 0.45, UpperWarning: 1.40, UpperCritical: 1.46}
}

// rails leaves out channel 5, the battery: its divider has to be switched on.
// P_VSOC_DUAL has no limits until it is known whether it needs the host.
func rails() []rail {
	v3 := sensor.Limits{LowerCritical: 2.82, LowerWarning: 2.96, UpperWarning: 3.62, UpperCritical: 3.75}
	v5 := sensor.Limits{LowerCritical: 4.29, LowerWarning: 4.50, UpperWarning: 5.47, UpperCritical: 5.68}
	v18 := sensor.Limits{LowerCritical: 1.55, LowerWarning: 1.63, UpperWarning: 1.98, UpperCritical: 2.06}
	return []rail{
		{0, "P_V12S", 16.25, sensor.Limits{LowerCritical: 10.27, LowerWarning: 10.79, UpperWarning: 13.13, UpperCritical: 13.65}, false},
		{1, "P_V5S", 6.425, v5, false},
		{2, "P_3V3S", 4.325, v3, false},
		{4, "P_VSOC_DUAL", 1.75, sensor.Limits{}, false},
		{6, "P_VCORE", 1.75, core(), false},
		{7, "P_VSOC", 1.75, core(), false},
		{8, "P_VDDQA", 1.75, sensor.Limits{LowerCritical: 1.02, LowerWarning: 1.07, UpperWarning: 1.32, UpperCritical: 1.36}, false},
		{10, "P_VPPA", 3.275, sensor.Limits{LowerCritical: 2.16, LowerWarning: 2.27, UpperWarning: 2.76, UpperCritical: 2.83}, false},
		{12, "P_1V8A", 2.45, v18, true},
		{13, "P_1V8S", 2.45, v18, false},
		{14, "P_3V3A", 4.325, v3, true},
		{15, "P_V5A", 6.425, v5, true},
	}
}

// channels has a bit for each ADC channel of a rail.
func channels() uint16 {
	var bits uint16
	for _, r := range rails() {
		bits |= 1 << r.channel
	}
	return bits
}

// Config configures [New].
type Config struct {
	// ADC and Tach are the engines. New sets their channels.
	ADC  adc.Config
	Tach pwmtach.Config
	// Host reports whether the host has power.
	Host func() bmcdev.PowerState
	// Log receives the changes of the sensors. The default is the default
	// logger.
	Log *slog.Logger
}

// DefaultConfig returns the configuration of the board. Host has to be set.
func DefaultConfig() Config {
	return Config{ADC: adc.DefaultConfig(), Tach: pwmtach.DefaultConfig()}
}

// Normalize fills defaults and reports whether the configuration is usable.
func (c *Config) Normalize() error {
	if c.Log == nil {
		c.Log = slog.Default()
	}
	if c.Host == nil {
		return fmt.Errorf("%w: no host", sensor.ErrConfig)
	}
	return nil
}

// Sensors are the running measurements.
type Sensors struct {
	rails, fans *sensor.Monitor
}

// New starts the ADC and the tachometers. The sensors of an engine that does
// not start are unavailable and say why.
func New(cfg Config) (*Sensors, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	log := cfg.Log.With(slog.String(keys.Component, "sensor"))

	cfg.ADC.Channels = channels()
	engine, adcErr := adc.New(cfg.ADC)
	if adcErr != nil {
		log.Error("the supply rails are not measured", "err", adcErr)
	} else {
		log.Info("ADC calibrated", slog.Int("offset", engine.Offset()))
	}
	volts := sensor.DefaultConfig()
	for _, r := range rails() {
		read := func() (haladc.Sample, error) { return haladc.Sample{}, adcErr }
		if adcErr == nil {
			ch, err := engine.Channel(r.channel)
			if err != nil {
				return nil, fmt.Errorf("sensors: %s: %w", r.name, err)
			}
			read = ch.Read
		}
		volts.Sensors = append(volts.Sensors, r.sensor(read))
	}

	cfg.Tach.Tachs = 1 << cpuFanTach
	tach, tachErr := pwmtach.New(cfg.Tach)
	if tachErr != nil {
		log.Error("the CPU fan is not measured", "err", tachErr)
	}
	fans := sensor.DefaultConfig()
	fans.Sensors = []sensor.Sensor{cpuFan(func() (uint32, error) {
		if tachErr != nil {
			return 0, tachErr
		}
		return tach.RPM(cpuFanTach)
	})}

	volts.Host, volts.Log = cfg.Host, cfg.Log
	fans.Host, fans.Log = cfg.Host, cfg.Log
	var s Sensors
	var err error
	if s.rails, err = sensor.New(volts); err != nil {
		return nil, err
	}
	if s.fans, err = sensor.New(fans); err != nil {
		return nil, err
	}
	return &s, nil
}

// RunRails measures the supply rails until ctx ends.
func (s *Sensors) RunRails(ctx context.Context) error { return s.rails.Run(ctx) }

// RunFans measures the fans until ctx ends. A fan that stands still takes
// seconds, so the fans do not share a loop with the rails.
func (s *Sensors) RunFans(ctx context.Context) error { return s.fans.Run(ctx) }

// Readings returns the last reading of each sensor.
func (s *Sensors) Readings() []sensor.Reading {
	return append(s.rails.Readings(), s.fans.Readings()...)
}

func (r rail) sensor(read func() (haladc.Sample, error)) sensor.Sensor {
	if r.limits != (sensor.Limits{}) {
		r.limits.Hysteresis = hysteresisSteps * r.step / perVolt
	}
	return sensor.Sensor{
		ID: r.name, Name: r.name, Unit: sensor.Volts, Limits: r.limits, HostOnly: !r.standby,
		Read: func() (float64, error) {
			v, err := read()
			return float64(v.Value) * r.step / perVolt, err
		},
	}
}

func cpuFan(rpm func() (uint32, error)) sensor.Sensor {
	return sensor.Sensor{
		ID: "CPU_FAN", Name: "CPU_FAN", Unit: sensor.RPM, HostOnly: true,
		Limits: sensor.Limits{LowerCritical: fanCritical, LowerWarning: fanWarning, Hysteresis: fanWarning - fanCritical},
		Read: func() (float64, error) {
			v, err := rpm()
			return float64(v), err
		},
	}
}
