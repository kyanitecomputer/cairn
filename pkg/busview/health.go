// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package busview

import v1 "src.kyanite.computer/schema/gen/go/schema/v1"

// SensorHealth returns the health of the worst sensor, unspecified without any.
// One that cannot be read may hide anything, so it counts as a warning, unless it
// says that this is fine, as sensors of a host that is off do.
func SensorHealth(sensors []Sensor) v1.Health {
	worst := v1.Health_HEALTH_UNSPECIFIED
	for _, s := range sensors {
		h := max(s.Reading.GetHealth(), v1.Health_HEALTH_OK)
		if s.Reading.GetUnavailable() && s.Reading.GetHealth() == v1.Health_HEALTH_UNSPECIFIED {
			h = v1.Health_HEALTH_WARNING
		}
		worst = max(worst, h)
	}
	return worst
}

// FanHealth returns the health of the worst fan control, unspecified without any.
func FanHealth(fans []*v1.FanReading) v1.Health {
	worst := v1.Health_HEALTH_UNSPECIFIED
	for _, f := range fans {
		worst = max(worst, f.GetHealth())
	}
	return worst
}

// BMCHealth returns how bad the worst problem of the BMC is, unspecified if its
// state is not known.
func BMCHealth(bmc *v1.BmcState) v1.Health {
	if bmc == nil {
		return v1.Health_HEALTH_UNSPECIFIED
	}
	worst := v1.Health_HEALTH_OK
	for _, p := range bmc.GetProblems() {
		worst = max(worst, p.GetSeverity())
	}
	return worst
}
