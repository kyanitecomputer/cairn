// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc

import (
	"context"

	"src.kyanite.computer/cairn/pkg/busview"
	"src.kyanite.computer/redfish/gen"
	"src.kyanite.computer/redfish/server"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

const (
	sensorsURI = "/redfish/v1/Chassis/" + chassisID + "/Sensors"
	fansURI    = "/redfish/v1/Chassis/" + chassisID + "/ThermalSubsystem/Fans"
)

func health(h v1.Health) gen.ResourceHealth {
	switch h {
	case v1.Health_HEALTH_OK:
		return gen.ResourceHealthOK
	case v1.Health_HEALTH_WARNING:
		return gen.ResourceHealthWarning
	case v1.Health_HEALTH_CRITICAL:
		return gen.ResourceHealthCritical
	}
	return ""
}

// managerStatus is the state of the BMC itself, without a health if that is not
// known.
func (p *provider) managerStatus() *gen.ResourceStatus {
	s := enabled()
	bmc := p.cfg.States.BMC()
	s.Health = health(busview.BMCHealth(bmc))
	switch bmc.GetPhase() {
	case v1.BmcPhase_BMC_PHASE_STARTING:
		s.State = gen.ResourceStateStarting
	case v1.BmcPhase_BMC_PHASE_UPDATING:
		s.State = gen.ResourceStateUpdating
	}
	return s
}

// chassisStatus has the health of the worst sensor.
func (p *provider) chassisStatus() *gen.ResourceStatus {
	s := enabled()
	s.Health = health(max(busview.SensorHealth(p.cfg.States.Sensors()), busview.FanHealth(p.cfg.States.Fans())))
	return s
}

func sensorStatus(r *v1.SensorReading) *gen.ResourceStatus {
	if r.GetUnavailable() {
		return &gen.ResourceStatus{State: gen.ResourceStateUnavailableOffline}
	}
	return &gen.ResourceStatus{State: gen.ResourceStateEnabled, Health: health(r.GetHealth())}
}

// value is the reading, or nil if there is none.
func value(r *v1.SensorReading) *float64 {
	if r.GetUnavailable() {
		return nil
	}
	return new(r.GetValue())
}

// sensor returns the sensor that prm names in key.
func (p *provider) sensor(prm server.Params, key string) (busview.Sensor, bool) {
	if p.hasChassis(prm) {
		for _, s := range p.cfg.States.Sensors() {
			if s.Info.GetSensorId() == prm.Get(key) {
				return s, true
			}
		}
	}
	return busview.Sensor{}, false
}

func (p *provider) ListSensor(_ context.Context, prm server.Params) ([]string, error) {
	if !p.hasChassis(prm) {
		return nil, notFound(prm)
	}
	uris := []string{}
	for _, s := range p.cfg.States.Sensors() {
		uris = append(uris, sensorsURI+"/"+s.Info.GetSensorId())
	}
	return uris, nil
}

func (p *provider) GetSensor(_ context.Context, prm server.Params) (*gen.Sensor, error) {
	s, ok := p.sensor(prm, "SensorId")
	if !ok {
		return nil, nil
	}
	r := &gen.Sensor{
		Id: s.Info.GetSensorId(), Name: s.Info.GetName(), Status: sensorStatus(s.Reading), Reading: value(s.Reading),
		Thresholds: thresholds(s.Info.GetLimits()),
	}
	switch s.Info.GetType() {
	case v1.SensorType_SENSOR_TYPE_VOLTAGE:
		r.ReadingType, r.ReadingUnits = gen.SensorReadingTypeVoltage, "V"
	case v1.SensorType_SENSOR_TYPE_TEMPERATURE:
		r.ReadingType, r.ReadingUnits = gen.SensorReadingTypeTemperature, "Cel"
	case v1.SensorType_SENSOR_TYPE_FAN_SPEED:
		r.ReadingType, r.ReadingUnits, r.PhysicalContext = gen.SensorReadingTypeRotational, "{rev}/min", gen.PhysicalContextFan
	}
	return r, nil
}

func (p *provider) PatchSensor(ctx context.Context, prm server.Params, patch *gen.SensorPatch) (*gen.Sensor, error) {
	if err := readOnly(patch); err != nil {
		return nil, err
	}
	return p.GetSensor(ctx, prm)
}

// thresholds returns nil for a sensor without limits.
func thresholds(l *v1.SensorLimits) *gen.SensorThresholds {
	if l == nil || l.LowerCritical == nil && l.LowerWarning == nil && l.UpperWarning == nil && l.UpperCritical == nil {
		return nil
	}
	at := func(v *float64) *gen.SensorThreshold {
		if v == nil {
			return nil
		}
		return &gen.SensorThreshold{Reading: v}
	}
	return &gen.SensorThresholds{
		LowerCritical: at(l.LowerCritical), LowerCaution: at(l.LowerWarning),
		UpperCaution: at(l.UpperWarning), UpperCritical: at(l.UpperCritical),
	}
}

// fanDuty returns the percentage that a fan is driven at, nil if it is not.
func (p *provider) fanDuty(id string) (duty *float64, h v1.Health) {
	for _, f := range p.cfg.States.Fans() {
		if f.GetFanId() != id {
			continue
		}
		if f.DutyPercent != nil {
			duty = new(float64(f.GetDutyPercent()))
		}
		return duty, f.GetHealth()
	}
	return nil, v1.Health_HEALTH_UNSPECIFIED
}

func isFan(s busview.Sensor) bool { return s.Info.GetType() == v1.SensorType_SENSOR_TYPE_FAN_SPEED }

// ListFan lists the fans that have a tachometer.
func (p *provider) ListFan(_ context.Context, prm server.Params) ([]string, error) {
	if !p.hasChassis(prm) {
		return nil, notFound(prm)
	}
	uris := []string{}
	for _, s := range p.cfg.States.Sensors() {
		if isFan(s) {
			uris = append(uris, fansURI+"/"+s.Info.GetSensorId())
		}
	}
	return uris, nil
}

func (p *provider) GetFan(_ context.Context, prm server.Params) (*gen.Fan, error) {
	s, ok := p.sensor(prm, "FanId")
	if !ok || !isFan(s) {
		return nil, nil
	}
	duty, control := p.fanDuty(s.Info.GetSensorId())
	status := sensorStatus(s.Reading)
	if !s.Reading.GetUnavailable() {
		status.Health = health(max(s.Reading.GetHealth(), control))
	}
	return &gen.Fan{
		Id: s.Info.GetSensorId(), Name: s.Info.GetName(), Status: status,
		SpeedPercent: &gen.SensorFanExcerpt{DataSourceUri: sensorsURI + "/" + s.Info.GetSensorId(), Reading: duty, SpeedRPM: value(s.Reading)},
	}, nil
}

func (p *provider) PatchFan(ctx context.Context, prm server.Params, patch *gen.FanPatch) (*gen.Fan, error) {
	if err := readOnly(patch); err != nil {
		return nil, err
	}
	return p.GetFan(ctx, prm)
}

func (p *provider) GetEnvironmentMetrics(_ context.Context, prm server.Params) (*gen.EnvironmentMetrics, error) {
	if !p.hasChassis(prm) {
		return nil, nil
	}
	m := &gen.EnvironmentMetrics{Id: "EnvironmentMetrics", Name: "Environment Metrics"}
	for _, s := range p.cfg.States.Sensors() {
		if isFan(s) {
			duty, _ := p.fanDuty(s.Info.GetSensorId())
			m.FanSpeedsPercent = append(m.FanSpeedsPercent, gen.SensorFanArrayExcerpt{
				DataSourceUri: sensorsURI + "/" + s.Info.GetSensorId(), DeviceName: s.Info.GetName(), Reading: duty, SpeedRPM: value(s.Reading),
			})
		}
	}
	return m, nil
}
