// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package sensors lists the supply rails, the temperatures and the fan of the
// MJ11-EC1. The scales and limits are those of the vendor's sensor records.
package sensors

import (
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/control"
	"src.kyanite.computer/cairn/pkg/sensor"
	"src.kyanite.computer/cairn/platform/ast2500/buses"
)

const (
	fanWarning  = 300
	fanCritical = 150

	// The vendor's hysteresis: three steps of an 8 bit sensor record, which are
	// four steps of the ADC each.
	hysteresisSteps = 3 * 4
	perVolt         = 1000

	temperatureHysteresis = 3

	cpuTemp     = "CPU0_TEMP"
	cpuFanTach  = "CPU_FAN"
	cpuCritical = 93

	cpuBus = 3
	// boardBus is channel 0 of the switch on I2C5. Channel 1 leads to the
	// voltage regulators of the processor and has no number on purpose.
	boardBus = 20
)

// Channels returns the I2C buses behind switches.
func Channels() []buses.Channel {
	return []buses.Channel{{Number: boardBus, Bus: 5, Addr: 0x71, Channel: 0}}
}

// Groups returns the sensors. A fan that stands still takes seconds to read, so
// it does not share a loop with the rails.
func Groups() []cairn.Control {
	return []cairn.Control{
		{Name: "rails", Sensors: rails()},
		{Name: "temperatures", Sensors: []cairn.Sensor{{
			Sensor: control.Sensor{Name: "MB_TEMP1", Kind: control.TMP75, Bus: boardBus, Address: 0x4c},
			Limits: sensor.Limits{UpperWarning: 85, UpperCritical: 90, Hysteresis: temperatureHysteresis},
		}}},
		{Name: "fans", Fans: []control.Fan{cpuFan()}, Sensors: []cairn.Sensor{
			{
				Sensor: control.Sensor{Name: cpuTemp, Kind: control.SBTSI, Bus: cpuBus, Address: 0x4c, HostOnly: true},
				Limits: sensor.Limits{UpperWarning: 88, UpperCritical: cpuCritical, Hysteresis: temperatureHysteresis},
			},
			{
				Sensor: control.Sensor{Name: cpuFanTach, Kind: control.Tach, Channel: 0, HostOnly: true},
				Limits: sensor.Limits{LowerCritical: fanCritical, LowerWarning: fanWarning, Hysteresis: fanWarning - fanCritical},
			},
		}},
	}
}

// cpuFan has the curve of the vendor's profile for the bare board. From 60 C on it
// has to give at least 70 %: if the BMC dies, the fan keeps its last duty.
func cpuFan() control.Fan {
	return control.Fan{
		Name: cpuFanTach, PWM: 0, Tach: cpuFanTach, Input: cpuTemp, MinDuty: 30, Critical: cpuCritical * 1000,
		Curve: []control.Point{{Temperature: 40_000, Duty: 30}, {Temperature: 75_000, Duty: 100}},
	}
}

// rails leaves out channel 5, the battery: its divider has to be switched on.
// P_VSOC_DUAL has no limits until it is known whether it needs the host.
func rails() []cairn.Sensor {
	const always, withHost = false, true
	v3 := sensor.Limits{LowerCritical: 2.82, LowerWarning: 2.96, UpperWarning: 3.62, UpperCritical: 3.75}
	v5 := sensor.Limits{LowerCritical: 4.29, LowerWarning: 4.50, UpperWarning: 5.47, UpperCritical: 5.68}
	v18 := sensor.Limits{LowerCritical: 1.55, LowerWarning: 1.63, UpperWarning: 1.98, UpperCritical: 2.06}
	core := sensor.Limits{LowerCritical: 0.40, LowerWarning: 0.45, UpperWarning: 1.40, UpperCritical: 1.46}
	return []cairn.Sensor{
		rail(0, "P_V12S", 16_250, sensor.Limits{LowerCritical: 10.27, LowerWarning: 10.79, UpperWarning: 13.13, UpperCritical: 13.65}, withHost),
		rail(1, "P_V5S", 6_425, v5, withHost),
		rail(2, "P_3V3S", 4_325, v3, withHost),
		rail(4, "P_VSOC_DUAL", 1_750, sensor.Limits{}, withHost),
		rail(6, "P_VCORE", 1_750, core, withHost),
		rail(7, "P_VSOC", 1_750, core, withHost),
		rail(8, "P_VDDQA", 1_750, sensor.Limits{LowerCritical: 1.02, LowerWarning: 1.07, UpperWarning: 1.32, UpperCritical: 1.36}, withHost),
		rail(10, "P_VPPA", 3_275, sensor.Limits{LowerCritical: 2.16, LowerWarning: 2.27, UpperWarning: 2.76, UpperCritical: 2.83}, withHost),
		rail(12, "P_1V8A", 2_450, v18, always),
		rail(13, "P_1V8S", 2_450, v18, withHost),
		rail(14, "P_3V3A", 4_325, v3, always),
		rail(15, "P_V5A", 6_425, v5, always),
	}
}

// rail returns a supply on a channel of the ADC. step is its voltage for one step
// of the ADC, in microvolts.
func rail(channel uint32, name string, step int32, limits sensor.Limits, hostOnly bool) cairn.Sensor {
	if limits != (sensor.Limits{}) {
		limits.Hysteresis = hysteresisSteps * float64(step) / perVolt / perVolt
	}
	return cairn.Sensor{
		Sensor: control.Sensor{Name: name, Kind: control.ADC, Channel: channel, Multiplier: step, Divisor: perVolt, HostOnly: hostOnly},
		Limits: limits,
	}
}
