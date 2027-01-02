// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package busview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/busmsg"
	"src.kyanite.computer/core/bus"
	"src.kyanite.computer/core/telemetry/keys"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

const (
	defaultMaxAge = 30 * time.Second
	askAgain      = 200 * time.Millisecond
	askTime       = 2 * time.Second
)

// ViewConfig configures a [View].
type ViewConfig struct {
	// Conn needs [CapRead], and [CapPower], [CapRestart] and [CapLocation] for
	// the requests.
	Conn *bus.Conn
	// Domain and Device are the ones of the management plane. The default
	// domain is "local".
	Domain, Device string
	// MaxAge is how old a value may get before it counts as unavailable. It
	// has to be longer than the publisher repeats itself.
	MaxAge time.Duration
	// Log receives the errors. The default is the default logger.
	Log *slog.Logger

	prefix string
}

// Normalize fills defaults and reports whether the configuration is usable.
func (c *ViewConfig) Normalize() error {
	if c.Conn == nil {
		return fmt.Errorf("%w: no connection", ErrConfig)
	}
	if c.Domain == "" {
		c.Domain = defaultDomain
	}
	if c.MaxAge <= 0 {
		c.MaxAge = defaultMaxAge
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	var err error
	c.prefix, err = prefix(c.Domain, c.Device)
	return err
}

// timed is a message and when it came in, by the clock of the reader: the time
// of day may jump.
type timed[M any] struct {
	msg *M
	at  time.Time
}

func (t timed[M]) fresh(maxAge time.Duration) bool { return t.msg != nil && time.Since(t.at) <= maxAge }

// ErrNoBus is what a request on a nil [View] returns.
var ErrNoBus = errors.New("the internal bus does not run")

// View is the last known state of everything. The messages it returns are
// shared, do not change them. A nil View is that of a BMC whose bus did not
// start: it knows nothing.
type View struct {
	cfg ViewConfig

	mu      sync.Mutex
	bmc     timed[v1.BmcState]
	host    timed[v1.HostState]
	led     timed[v1.IndicatorState]
	sensors map[string]timed[v1.SensorReading]
	infos   map[string]*v1.SensorInfo
	order   []string // the IDs of the sensors as they came
	fans    map[string]timed[v1.FanReading]
}

// Sensor is a sensor and its last reading. Neither is nil.
type Sensor struct {
	Info    *v1.SensorInfo
	Reading *v1.SensorReading
}

// NewView returns a view that knows nothing until [View.Run] runs.
func NewView(cfg ViewConfig) (*View, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return &View{cfg: cfg, sensors: make(map[string]timed[v1.SensorReading]), infos: make(map[string]*v1.SensorInfo), fans: make(map[string]timed[v1.FanReading])}, nil
}

// Run follows the states until ctx ends.
func (v *View) Run(ctx context.Context) error {
	for subject, take := range map[string]func([]byte) error{
		subjectBMC: v.takeBMC, subjectHost: v.takeHost, subjectLED: v.takeLED, subjectSensor + "*": v.takeSensor,
		subjectFan + "*": v.takeFan,
	} {
		sub, err := v.cfg.Conn.Subscribe(v.cfg.prefix+subject, func(m *nats.Msg) {
			if err := take(m.Data); err != nil {
				v.log(ctx, fmt.Sprintf("bad message on %s: %v", m.Subject, err))
			}
		})
		if err != nil {
			return fmt.Errorf("busview: subscribe to %s: %w", subject, err)
		}
		defer func() { _ = sub.Unsubscribe() }()
	}
	// The publisher may start later. Its first round then brings the same.
	for v.ask(ctx) != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(askAgain):
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

// ask takes a snapshot. A state that was published since the subscription is
// kept, as the snapshot may be older.
func (v *View) ask(ctx context.Context) error {
	m, err := v.request(ctx, subjectGet, &v1.GetBmcSnapshotRequest{})
	if err != nil {
		return err
	}
	var s v1.BmcSnapshot
	if err := s.UnmarshalVT(m.Data); err != nil {
		v.log(ctx, fmt.Sprintf("bad snapshot: %v", err))
		return err
	}
	now := time.Now()
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.bmc.msg == nil {
		v.bmc = timed[v1.BmcState]{s.GetBmc(), now}
	}
	if v.host.msg == nil {
		v.host = timed[v1.HostState]{s.GetHost(), now}
	}
	if v.led.msg == nil {
		v.led = timed[v1.IndicatorState]{s.GetIndicators(), now}
	}
	for _, i := range s.GetSensorInfos() {
		v.infos[i.GetSensorId()] = i
	}
	early := v.order
	v.order = nil
	for _, r := range s.GetSensors() {
		v.order = append(v.order, r.GetSensorId())
		if _, ok := v.sensors[r.GetSensorId()]; !ok {
			v.sensors[r.GetSensorId()] = timed[v1.SensorReading]{r, now}
		}
	}
	for _, f := range s.GetFans() {
		if _, ok := v.fans[f.GetFanId()]; !ok {
			v.fans[f.GetFanId()] = timed[v1.FanReading]{f, now}
		}
	}
	for _, id := range early {
		v.know(id)
	}
	return nil
}

// know puts a sensor at the end of the order if it is new.
func (v *View) know(id string) {
	for _, o := range v.order {
		if o == id {
			return
		}
	}
	v.order = append(v.order, id)
}

func (v *View) takeBMC(b []byte) error {
	m := new(v1.BmcState)
	if err := m.UnmarshalVT(b); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.bmc = timed[v1.BmcState]{m, time.Now()}
	return nil
}

func (v *View) takeHost(b []byte) error {
	m := new(v1.HostState)
	if err := m.UnmarshalVT(b); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.host = timed[v1.HostState]{m, time.Now()}
	return nil
}

func (v *View) takeLED(b []byte) error {
	m := new(v1.IndicatorState)
	if err := m.UnmarshalVT(b); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.led = timed[v1.IndicatorState]{m, time.Now()}
	return nil
}

func (v *View) takeSensor(b []byte) error {
	m := new(v1.SensorReading)
	if err := m.UnmarshalVT(b); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.know(m.GetSensorId())
	v.sensors[m.GetSensorId()] = timed[v1.SensorReading]{m, time.Now()}
	return nil
}

func (v *View) takeFan(b []byte) error {
	m := new(v1.FanReading)
	if err := m.UnmarshalVT(b); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.fans[m.GetFanId()] = timed[v1.FanReading]{m, time.Now()}
	return nil
}

// BMC returns the state of the BMC, and nil if it is unknown or too old.
func (v *View) BMC() *v1.BmcState {
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.bmc.fresh(v.cfg.MaxAge) {
		return nil
	}
	return v.bmc.msg
}

// Host returns the state of the host, and nil if there is none, or it is unknown
// or too old.
func (v *View) Host() *v1.HostState {
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.host.fresh(v.cfg.MaxAge) {
		return nil
	}
	return v.host.msg
}

// Indicators returns what the LEDs show that people switch, and nil if there are
// none, or it is unknown or too old.
func (v *View) Indicators() *v1.IndicatorState {
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.led.fresh(v.cfg.MaxAge) {
		return nil
	}
	return v.led.msg
}

// Sensors returns the sensors with their last readings, in the order of the
// board. A reading that is too old is unavailable.
func (v *View) Sensors() []Sensor {
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	rs := make([]Sensor, 0, len(v.order))
	for _, id := range v.order {
		t := v.sensors[id]
		r := t.msg
		if !t.fresh(v.cfg.MaxAge) {
			r = &v1.SensorReading{
				NodeId: r.GetNodeId(), SensorId: id, Type: r.GetType(), Unit: r.GetUnit(),
				Timestamp: r.GetTimestamp(), Unavailable: true, Reason: "no news of it",
			}
		}
		info := v.infos[id]
		if info == nil {
			info = &v1.SensorInfo{SensorId: id, Name: id, Type: r.GetType(), Unit: r.GetUnit()}
		}
		rs = append(rs, Sensor{info, r})
	}
	return rs
}

// Fans returns what the fans do, by their names. One that there is no news of is
// left out: what it does is not known.
func (v *View) Fans() []*v1.FanReading {
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	var fs []*v1.FanReading
	for _, id := range slices.Sorted(maps.Keys(v.fans)) {
		if f := v.fans[id]; f.fresh(v.cfg.MaxAge) {
			fs = append(fs, f.msg)
		}
	}
	return fs
}

// RequestPower asks for a power action. It returns once the request was accepted
// or refused, with the errors of bmcdev. After an error of the bus itself the
// request may have been accepted all the same.
func (v *View) RequestPower(ctx context.Context, r bmcdev.PowerRequest) error {
	if v == nil {
		return ErrNoBus
	}
	t, ok := resetTypes[r.Action]
	if !ok {
		return bmcdev.ErrPowerUnsupported
	}
	_, err := v.request(ctx, subjectPower, &v1.HostPowerRequest{
		Reset_:    &v1.ResetRequest{Id: v.cfg.Device, ResetType: t},
		Requester: &v1.Requester{Account: r.Actor, Source: r.Source},
	})
	return err
}

// Restart asks the BMC to restart, for an account that came in over source. It
// returns once that was accepted or refused, with the errors of bmcstate.
func (v *View) Restart(ctx context.Context, account, source string) error {
	if v == nil {
		return ErrNoBus
	}
	_, err := v.request(ctx, subjectRestart, &v1.BmcRestartRequest{
		Requester: &v1.Requester{Account: account, Source: source},
	})
	return err
}

// SetLocation switches the location LED, for an account that came in over source.
// It returns once that is done.
func (v *View) SetLocation(ctx context.Context, on bool, account, source string) error {
	if v == nil {
		return ErrNoBus
	}
	_, err := v.request(ctx, subjectLocation, &v1.SetLocationIndicatorRequest{
		Active: on, Requester: &v1.Requester{Account: account, Source: source},
	})
	return err
}

func (v *View) request(ctx context.Context, subject string, m busmsg.Message) (*nats.Msg, error) {
	b, err := m.MarshalVT()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, askTime+answerTime)
	defer cancel()
	answer, err := v.cfg.Conn.Request(ctx, v.cfg.prefix+subject, b)
	if err != nil {
		return nil, fmt.Errorf("busview: %s: %w", subject, err)
	}
	return answer, refusals.Check(answer)
}

func (v *View) log(ctx context.Context, msg string) {
	v.cfg.Log.LogAttrs(ctx, slog.LevelWarn, msg, slog.String(keys.Component, component))
}
