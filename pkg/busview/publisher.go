// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package busview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"google.golang.org/protobuf/types/known/timestamppb"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/bmcstate"
	"src.kyanite.computer/cairn/pkg/busmsg"
	"src.kyanite.computer/cairn/pkg/control"
	"src.kyanite.computer/cairn/pkg/hostpower"
	"src.kyanite.computer/cairn/pkg/sensor"
	"src.kyanite.computer/core/bus"
	"src.kyanite.computer/core/telemetry/keys"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

const (
	defaultRepeat = 10 * time.Second
	defaultLook   = time.Second
	// answerTime bounds how long the owner of a state may think about a
	// request.
	answerTime = 5 * time.Second
	component  = "busview"
)

// PublisherConfig configures a [Publisher].
type PublisherConfig struct {
	// Conn needs [CapPublish].
	Conn *bus.Conn
	// Domain and Device are the ones of the management plane. The default
	// domain is "local".
	Domain, Device string
	// Sensors returns the last readings. It is nil on a BMC without sensors.
	Sensors func() []sensor.Reading
	// Fans returns what the fans do. It is nil on a BMC that controls none.
	Fans func() []control.FanStatus
	// Power and Restart carry out the requests. They return once the request
	// was accepted or refused. Nil refuses all.
	Power   func(context.Context, bmcdev.PowerRequest) error
	Restart func(bmcstate.Reason) error
	// Location switches the location LED for an account that came in over
	// source. Nil refuses it.
	Location func(on bool, account, source string) error
	// Repeat is how often everything is published without a change, and Look
	// how often the sensors are looked at.
	Repeat, Look time.Duration
	// Log receives the errors. The default is the default logger.
	Log *slog.Logger

	prefix string
}

// Normalize fills defaults and reports whether the configuration is usable.
func (c *PublisherConfig) Normalize() error {
	if c.Conn == nil {
		return fmt.Errorf("%w: no connection", ErrConfig)
	}
	if c.Domain == "" {
		c.Domain = defaultDomain
	}
	if c.Repeat <= 0 {
		c.Repeat = defaultRepeat
	}
	if c.Look <= 0 {
		c.Look = defaultLook
	}
	if c.Sensors == nil {
		c.Sensors = func() []sensor.Reading { return nil }
	}
	if c.Fans == nil {
		c.Fans = func() []control.FanStatus { return nil }
	}
	if c.Power == nil {
		c.Power = func(context.Context, bmcdev.PowerRequest) error { return bmcdev.ErrPowerUnsupported }
	}
	if c.Restart == nil {
		c.Restart = func(bmcstate.Reason) error { return errors.ErrUnsupported }
	}
	if c.Location == nil {
		c.Location = func(bool, string, string) error { return ErrNoLocation }
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	var err error
	c.prefix, err = prefix(c.Domain, c.Device)
	return err
}

// Publisher puts the states on the bus.
type Publisher struct {
	cfg  PublisherConfig
	wake chan struct{}

	mu              sync.Mutex
	bmc             *v1.BmcState  // nil until SetBMC
	host            *v1.HostState // nil without a host
	panel           v1.PanelButtons
	led             *v1.IndicatorState // nil without a location LED
	bmcNew, hostNew bool               // not published yet
	ledNew          bool
	judged          map[string]sensor.State
	driven          map[string]control.FanStatus
	failed          bool // whether the last publish failed, to log it once
}

// NewPublisher returns a publisher. Nothing is published until
// [Publisher.Run] runs.
func NewPublisher(cfg PublisherConfig) (*Publisher, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return &Publisher{cfg: cfg, wake: make(chan struct{}, 1), judged: make(map[string]sensor.State), driven: make(map[string]control.FanStatus)}, nil
}

// SetBMC takes a new state of the BMC. It never waits for the bus, and so can be
// the Changed of [bmcstate.Config]. Of states that follow each other at once
// only the last one may be published.
func (p *Publisher) SetBMC(s bmcstate.Status) {
	m := &v1.BmcState{Phase: phase(s.State), Since: timestamppb.New(s.Since)}
	for _, pr := range s.Problems {
		severity := v1.Health_HEALTH_WARNING
		if pr.Critical {
			severity = v1.Health_HEALTH_CRITICAL
		}
		m.Problems = append(m.Problems, &v1.BmcProblem{Part: pr.Part, Text: pr.Text, Severity: severity})
	}
	p.mu.Lock()
	p.bmc, p.bmcNew = m, true
	p.mu.Unlock()
	p.poke()
}

// SetHost takes a new state of the host, like [Publisher.SetBMC], and what can be
// done to it.
func (p *Publisher) SetHost(s hostpower.Status, actions []bmcdev.PowerAction) {
	m := &v1.HostState{PowerState: powerState(s.Power), Fault: s.Fault, Since: timestamppb.New(s.Since), Cause: s.Cause}
	for _, a := range actions {
		m.ResetTypes = append(m.ResetTypes, resetTypes[a])
	}
	p.mu.Lock()
	m.PanelButtons = p.panel
	p.host, p.hostNew = m, true
	p.mu.Unlock()
	p.poke()
}

// SetPanel takes who handles the buttons of the front panel.
func (p *Publisher) SetPanel(b v1.PanelButtons) {
	p.mu.Lock()
	p.panel = b
	if h := p.host; h != nil {
		// The old message may be on its way out, so it stays as it is.
		p.host = &v1.HostState{PowerState: h.PowerState, Fault: h.Fault, Since: h.Since, Cause: h.Cause, ResetTypes: h.ResetTypes, PanelButtons: b}
		p.hostNew = true
	}
	p.mu.Unlock()
	p.poke()
}

// SetLocation takes whether the location LED is lit, like [Publisher.SetBMC].
func (p *Publisher) SetLocation(on bool) {
	p.mu.Lock()
	p.led, p.ledNew = &v1.IndicatorState{LocationActive: on}, true
	p.mu.Unlock()
	p.poke()
}

func (p *Publisher) poke() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Run publishes and answers until ctx ends.
func (p *Publisher) Run(ctx context.Context) error {
	for subject, answer := range map[string]func(context.Context, []byte) *nats.Msg{
		subjectGet: p.snapshot, subjectPower: p.power, subjectRestart: p.restart, subjectLocation: p.location,
	} {
		sub, err := p.cfg.Conn.Subscribe(p.cfg.prefix+subject, func(m *nats.Msg) {
			ctx, cancel := context.WithTimeout(ctx, answerTime)
			defer cancel()
			if err := m.RespondMsg(answer(ctx, m.Data)); err != nil {
				p.log(ctx, fmt.Sprintf("answer %s: %v", subject, err))
			}
		})
		if err != nil {
			return fmt.Errorf("busview: subscribe to %s: %w", subject, err)
		}
		defer func() { _ = sub.Unsubscribe() }()
	}

	look, repeat := time.NewTicker(p.cfg.Look), time.NewTicker(p.cfg.Repeat)
	defer look.Stop()
	defer repeat.Stop()
	all := true
	for {
		p.publish(ctx, all)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.wake:
			all = false
		case <-look.C:
			all = false
		case <-repeat.C:
			all = true
		}
	}
}

// publish sends what changed, or everything.
func (p *Publisher) publish(ctx context.Context, all bool) {
	p.mu.Lock()
	bmc, host, led := p.bmc, p.host, p.led
	bmcNew, hostNew, ledNew := p.bmcNew || all, p.hostNew || all, p.ledNew || all
	p.bmcNew, p.hostNew, p.ledNew = false, false, false
	p.mu.Unlock()

	var errs []error
	if bmc != nil && bmcNew {
		errs = append(errs, p.send(subjectBMC, bmc))
	}
	if host != nil && hostNew {
		errs = append(errs, p.send(subjectHost, host))
	}
	if led != nil && ledNew {
		errs = append(errs, p.send(subjectLED, led))
	}
	for _, r := range p.cfg.Sensors() {
		if was, ok := p.judged[r.Sensor.ID]; ok && was == r.State && !all {
			continue
		}
		p.judged[r.Sensor.ID] = r.State
		errs = append(errs, p.send(subjectSensor+r.Sensor.ID, p.reading(r)))
	}
	for _, f := range p.cfg.Fans() {
		// The speed is never the same twice and is that of the sensor anyway.
		now := f
		now.RPM = 0
		if was, ok := p.driven[f.Name]; ok && was == now && !all {
			continue
		}
		p.driven[f.Name] = now
		errs = append(errs, p.send(subjectFan+f.Name, fan(f)))
	}
	// What was lost comes again with the next repeat.
	err := errors.Join(errs...)
	if err != nil && !p.failed {
		p.log(ctx, fmt.Sprintf("publish: %v", err))
	}
	p.failed = err != nil
}

func (p *Publisher) send(subject string, m busmsg.Message) error {
	b, err := m.MarshalVT()
	if err != nil {
		return err
	}
	return p.cfg.Conn.Publish(p.cfg.prefix+subject, b)
}

func (p *Publisher) log(ctx context.Context, msg string) {
	p.cfg.Log.LogAttrs(ctx, slog.LevelWarn, msg, slog.String(keys.Component, component))
}

func (p *Publisher) snapshot(context.Context, []byte) *nats.Msg {
	p.mu.Lock()
	s := &v1.BmcSnapshot{Bmc: p.bmc, Host: p.host, Indicators: p.led}
	p.mu.Unlock()
	for _, r := range p.cfg.Sensors() {
		s.Sensors = append(s.Sensors, p.reading(r))
		s.SensorInfos = append(s.SensorInfos, info(r.Sensor))
	}
	for _, f := range p.cfg.Fans() {
		s.Fans = append(s.Fans, fan(f))
	}
	return refusals.Reply(s)
}

func (p *Publisher) power(ctx context.Context, data []byte) *nats.Msg {
	var r v1.HostPowerRequest
	if err := r.UnmarshalVT(data); err != nil {
		return refusals.Refuse(err)
	}
	if err := p.cfg.Power(ctx, bmcdev.PowerRequest{
		Action: action(r.GetReset_().GetResetType()),
		Actor:  r.GetRequester().GetAccount(),
		Source: r.GetRequester().GetSource(),
	}); err != nil {
		return refusals.Refuse(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return refusals.Reply(&v1.ResetResponse{PowerState: p.host.GetPowerState(), AcceptedAt: timestamppb.Now()})
}

func (p *Publisher) restart(_ context.Context, data []byte) *nats.Msg {
	var r v1.BmcRestartRequest
	if err := r.UnmarshalVT(data); err != nil {
		return refusals.Refuse(err)
	}
	who := r.GetRequester()
	if who.GetAccount() == "" {
		return refusals.Refuse(errors.New("busview: a request without an account"))
	}
	if err := p.cfg.Restart(bmcstate.Reason{Text: "asked for by " + who.GetSource(), Actor: who.GetAccount()}); err != nil {
		return refusals.Refuse(err)
	}
	return refusals.Reply(&v1.BmcRestartResponse{})
}

func (p *Publisher) location(_ context.Context, data []byte) *nats.Msg {
	var r v1.SetLocationIndicatorRequest
	if err := r.UnmarshalVT(data); err != nil {
		return refusals.Refuse(err)
	}
	if err := p.cfg.Location(r.GetActive(), r.GetRequester().GetAccount(), r.GetRequester().GetSource()); err != nil {
		return refusals.Refuse(err)
	}
	return refusals.Reply(&v1.IndicatorState{LocationActive: r.GetActive()})
}

func (p *Publisher) reading(r sensor.Reading) *v1.SensorReading {
	m := &v1.SensorReading{
		NodeId: p.cfg.Device, SensorId: r.Sensor.ID, Type: sensorType(r.Sensor.Unit), Unit: string(r.Sensor.Unit),
		Value: r.Value, Timestamp: timestamppb.New(r.Time),
	}
	switch r.State {
	case sensor.Unavailable:
		m.Unavailable, m.Value = true, 0
		if r.Err != nil {
			m.Reason = r.Err.Error()
		}
	case sensor.Asleep:
		m.Unavailable, m.Value, m.Health, m.Reason = true, 0, v1.Health_HEALTH_OK, sensor.ErrAsleep.Error()
	case sensor.OK:
		m.Health = v1.Health_HEALTH_OK
	case sensor.Warning:
		m.Health = v1.Health_HEALTH_WARNING
	case sensor.Critical:
		m.Health = v1.Health_HEALTH_CRITICAL
	}
	return m
}

// fan describes what a fan does. It has no duty while it is released.
func fan(f control.FanStatus) *v1.FanReading {
	m := &v1.FanReading{
		FanId: f.Name, Rpm: new(uint32(max(f.RPM, 0))), Released: f.Reason != 0, Health: v1.Health_HEALTH_OK, Timestamp: timestamppb.Now(),
	}
	if f.Curve > 0 {
		m.CurvePercent = new(uint32(f.Curve))
	}
	if !m.Released {
		m.DutyPercent = new(uint32(max(f.Duty, 0)))
		return m
	}
	m.Reason = f.Reason.String()
	switch {
	case f.Reason == control.NoInput:
		m.Health = v1.Health_HEALTH_WARNING
	case f.Reason.Fault():
		m.Health = v1.Health_HEALTH_CRITICAL
	}
	return m
}

// info describes a sensor. A limit of zero is none.
func info(s *sensor.Sensor) *v1.SensorInfo {
	limit := func(v float64) *float64 {
		if v == 0 {
			return nil
		}
		return &v
	}
	l := s.Limits
	return &v1.SensorInfo{
		SensorId: s.ID, Name: s.Name, Type: sensorType(s.Unit), Unit: string(s.Unit), HostOnly: s.HostOnly,
		Limits: &v1.SensorLimits{
			LowerCritical: limit(l.LowerCritical), LowerWarning: limit(l.LowerWarning),
			UpperWarning: limit(l.UpperWarning), UpperCritical: limit(l.UpperCritical),
		},
	}
}

func sensorType(u sensor.Unit) v1.SensorType {
	switch u {
	case sensor.Volts:
		return v1.SensorType_SENSOR_TYPE_VOLTAGE
	case sensor.RPM:
		return v1.SensorType_SENSOR_TYPE_FAN_SPEED
	case sensor.Celsius:
		return v1.SensorType_SENSOR_TYPE_TEMPERATURE
	}
	return v1.SensorType_SENSOR_TYPE_UNSPECIFIED
}

func phase(s bmcstate.State) v1.BmcPhase {
	switch s {
	case bmcstate.Starting:
		return v1.BmcPhase_BMC_PHASE_STARTING
	case bmcstate.Ready:
		return v1.BmcPhase_BMC_PHASE_READY
	case bmcstate.Degraded:
		return v1.BmcPhase_BMC_PHASE_DEGRADED
	case bmcstate.Updating:
		return v1.BmcPhase_BMC_PHASE_UPDATING
	case bmcstate.Restarting:
		return v1.BmcPhase_BMC_PHASE_RESTARTING
	}
	return v1.BmcPhase_BMC_PHASE_UNSPECIFIED
}

func powerState(s bmcdev.PowerState) v1.PowerState {
	switch s {
	case bmcdev.PowerOn:
		return v1.PowerState_POWER_STATE_ON
	case bmcdev.PowerOff:
		return v1.PowerState_POWER_STATE_OFF
	case bmcdev.PoweringOn:
		return v1.PowerState_POWER_STATE_POWERING_ON
	case bmcdev.PoweringOff:
		return v1.PowerState_POWER_STATE_POWERING_OFF
	}
	return v1.PowerState_POWER_STATE_UNSPECIFIED
}
