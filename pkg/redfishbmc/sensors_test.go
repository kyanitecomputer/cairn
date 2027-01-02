// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc_test

import (
	"net/http"
	"testing"

	"src.kyanite.computer/cairn/pkg/busview"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

const (
	sensorsPath = "/redfish/v1/Chassis/1/Sensors"
	fansPath    = "/redfish/v1/Chassis/1/ThermalSubsystem/Fans"
)

func rail(id string, r *v1.SensorReading) busview.Sensor {
	return busview.Sensor{
		Info: &v1.SensorInfo{
			SensorId: id, Name: id, Type: v1.SensorType_SENSOR_TYPE_VOLTAGE,
			Limits: &v1.SensorLimits{LowerWarning: new(11.0), UpperCritical: new(13.5)},
		},
		Reading: r,
	}
}

func fan(id string, r *v1.SensorReading) busview.Sensor {
	return busview.Sensor{Info: &v1.SensorInfo{SensorId: id, Name: id, Type: v1.SensorType_SENSOR_TYPE_FAN_SPEED}, Reading: r}
}

func object(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	o, ok := m[key].(map[string]any)
	if !ok {
		t.Fatalf("no %s in %v", key, m)
	}
	return o
}

func TestSensors(t *testing.T) {
	r := newRig(t, nil)
	r.board.States.Measured = []busview.Sensor{
		rail("P_12V", &v1.SensorReading{Value: 12.1, Health: v1.Health_HEALTH_OK}),
		rail("P_12V_B", &v1.SensorReading{Unavailable: true}),
		fan("CPU_FAN", &v1.SensorReading{Value: 2100, Health: v1.Health_HEALTH_WARNING}),
	}
	if n := r.get(t, "reader", sensorsPath)["Members@odata.count"]; n != 3.0 {
		t.Errorf("%v sensors, want 3", n)
	}

	volts := r.get(t, "reader", sensorsPath+"/P_12V")
	if volts["Reading"] != 12.1 || volts["ReadingUnits"] != "V" || volts["ReadingType"] != "Voltage" {
		t.Errorf("volts = %v", volts)
	}
	if s := object(t, volts, "Status"); s["State"] != "Enabled" || s["Health"] != "OK" {
		t.Errorf("status = %v", s)
	}
	limits := object(t, volts, "Thresholds")
	if len(limits) != 2 || object(t, limits, "LowerCaution")["Reading"] != 11.0 || object(t, limits, "UpperCritical")["Reading"] != 13.5 {
		t.Errorf("thresholds = %v", limits)
	}

	broken := r.get(t, "reader", sensorsPath+"/P_12V_B")
	if v, ok := broken["Reading"]; ok {
		t.Errorf("a sensor that cannot be read has the value %v", v)
	}
	if s := object(t, broken, "Status"); s["State"] != "UnavailableOffline" || s["Health"] != nil {
		t.Errorf("status = %v", s)
	}

	if n := r.get(t, "reader", fansPath)["Members@odata.count"]; n != 1.0 {
		t.Errorf("%v fans, want 1", n)
	}
	speed := object(t, r.get(t, "reader", fansPath+"/CPU_FAN"), "SpeedPercent")
	if speed["SpeedRPM"] != 2100.0 || speed["DataSourceUri"] != sensorsPath+"/CPU_FAN" {
		t.Errorf("speed = %v", speed)
	}
	for _, path := range []string{fansPath + "/P_12V", sensorsPath + "/none", "/redfish/v1/Chassis/2/Sensors"} {
		if w := r.do("reader", http.MethodGet, path, ""); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d", path, w.Code)
		}
	}
	if w := r.do("admin", http.MethodPatch, sensorsPath+"/P_12V", `{"UserLabel":"x"}`); w.Code != http.StatusBadRequest {
		t.Errorf("PATCH = %d", w.Code)
	}
}

func TestChassisHealth(t *testing.T) {
	ok, off := &v1.SensorReading{Health: v1.Health_HEALTH_OK}, &v1.SensorReading{}
	for name, tt := range map[string]struct {
		readings []*v1.SensorReading
		want     any
	}{
		"no sensors":            {nil, nil},
		"not judged":            {[]*v1.SensorReading{off}, "OK"},
		"one is asleep":         {[]*v1.SensorReading{ok, {Unavailable: true, Health: v1.Health_HEALTH_OK}}, "OK"},
		"one cannot be read":    {[]*v1.SensorReading{ok, {Unavailable: true}}, "Warning"},
		"the worst one decides": {[]*v1.SensorReading{ok, {Health: v1.Health_HEALTH_CRITICAL}, {Unavailable: true}}, "Critical"},
	} {
		r := newRig(t, nil)
		for _, reading := range tt.readings {
			r.board.States.Measured = append(r.board.States.Measured, rail("x", reading))
		}
		if got := object(t, r.get(t, "reader", "/redfish/v1/Chassis/1"), "Status")["Health"]; got != tt.want {
			t.Errorf("%s: health %v, want %v", name, got, tt.want)
		}
	}
}

func TestManagerHealth(t *testing.T) {
	store := []*v1.BmcProblem{{Part: "store", Severity: v1.Health_HEALTH_CRITICAL}}
	for name, tt := range map[string]struct {
		state         *v1.BmcState
		phase, health any
	}{
		"unknown":  {nil, "Enabled", nil},
		"starting": {&v1.BmcState{Phase: v1.BmcPhase_BMC_PHASE_STARTING}, "Starting", "OK"},
		"ready":    {&v1.BmcState{Phase: v1.BmcPhase_BMC_PHASE_READY}, "Enabled", "OK"},
		"degraded": {&v1.BmcState{Phase: v1.BmcPhase_BMC_PHASE_DEGRADED, Problems: store}, "Enabled", "Critical"},
	} {
		r := newRig(t, nil)
		r.board.States.State = tt.state
		if s := object(t, r.get(t, "reader", "/redfish/v1/Managers/bmc"), "Status"); s["State"] != tt.phase || s["Health"] != tt.health {
			t.Errorf("%s: %v", name, s)
		}
	}
}

func TestFanControl(t *testing.T) {
	r := newRig(t, nil)
	r.board.States.Measured = []busview.Sensor{fan("CPU_FAN", &v1.SensorReading{Value: 2100, Health: v1.Health_HEALTH_OK})}
	path := fansPath + "/CPU_FAN"

	r.board.States.Driven = []*v1.FanReading{{FanId: "CPU_FAN", DutyPercent: new(uint32(44)), Health: v1.Health_HEALTH_OK}}
	if got := object(t, r.get(t, "reader", path), "SpeedPercent")["Reading"]; got != 44.0 {
		t.Errorf("duty %v, want 44", got)
	}
	r.board.States.Driven = []*v1.FanReading{{FanId: "CPU_FAN", Released: true, CurvePercent: new(uint32(44)), Health: v1.Health_HEALTH_CRITICAL}}
	got := r.get(t, "reader", path)
	if d, ok := object(t, got, "SpeedPercent")["Reading"]; ok {
		t.Errorf("a released fan has the duty %v", d)
	}
	if h := object(t, got, "Status")["Health"]; h != "Critical" {
		t.Errorf("health of the fan %v", h)
	}
	if h := object(t, r.get(t, "reader", "/redfish/v1/Chassis/1"), "Status")["Health"]; h != "Critical" {
		t.Errorf("health of the chassis %v", h)
	}
}
