// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package busview_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/bmcstate"
	"src.kyanite.computer/cairn/pkg/busview"
	"src.kyanite.computer/cairn/pkg/control"
	"src.kyanite.computer/cairn/pkg/hostpower"
	"src.kyanite.computer/cairn/pkg/sensor"
	"src.kyanite.computer/core/auth"
	"src.kyanite.computer/core/bus"
	"src.kyanite.computer/core/mgmt"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

const device = "bmc1"

// readings is a set of sensors that a test changes.
type readings struct {
	mu sync.Mutex
	r  []sensor.Reading
}

func (r *readings) get() []sensor.Reading {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]sensor.Reading(nil), r.r...)
}

func (r *readings) set(i int, s sensor.State, v float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.r[i].State, r.r[i].Value = s, v
}

func plane(t *testing.T) *mgmt.Plane {
	t.Helper()
	pb := auth.NewPolicy().DenySystem()
	busview.Allow(pb, "reader", "redfish")
	policy, err := pb.Build()
	if err != nil {
		t.Fatal(err)
	}
	p, err := mgmt.Start(mgmt.Config{Domain: "local", Device: device, Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Server().Shutdown)
	return p
}

func connect(t *testing.T, p *mgmt.Plane, name string, caps ...auth.Capability) *bus.Conn {
	t.Helper()
	c, err := p.ConnectLocal(name, caps...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// run runs a service until the end of the test, or until stop.
func run(t *testing.T, service func(context.Context) error) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = service(ctx); close(done) }()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	return stop
}

func publisher(t *testing.T, p *mgmt.Plane, cfg busview.PublisherConfig) *busview.Publisher {
	t.Helper()
	cfg.Conn, cfg.Device = connect(t, p, "state", busview.CapPublish), device
	cfg.Log = slog.New(slog.DiscardHandler)
	if cfg.Look == 0 {
		cfg.Look = 10 * time.Millisecond
	}
	pub, err := busview.NewPublisher(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

func view(t *testing.T, p *mgmt.Plane, name string, maxAge time.Duration, caps ...auth.Capability) *busview.View {
	t.Helper()
	v, err := busview.NewView(busview.ViewConfig{
		Conn:   connect(t, p, name, append(caps, busview.CapRead)...),
		Device: device, MaxAge: maxAge, Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	run(t, v.Run)
	return v
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("never: %s", what)
}

func TestStates(t *testing.T) {
	p := plane(t)
	rs := &readings{r: []sensor.Reading{
		{Sensor: &sensor.Sensor{
			ID: "P_12V", Name: "12 V", Unit: sensor.Volts, HostOnly: true, Limits: sensor.Limits{LowerWarning: 11, UpperCritical: 13},
		}, State: sensor.OK, Value: 12.1},
		{Sensor: &sensor.Sensor{ID: "CPU_FAN", Unit: sensor.RPM}, State: sensor.Unavailable, Value: 7, Err: errors.New("no pulses")},
	}}
	// Everything later than the first round comes from changes.
	pub := publisher(t, p, busview.PublisherConfig{Sensors: rs.get, Repeat: time.Hour})
	pub.SetBMC(bmcstate.Status{State: bmcstate.Starting})
	run(t, pub.Run)
	v := view(t, p, "reader", 0)

	eventually(t, "the snapshot", func() bool { return v.BMC() != nil && len(v.Sensors()) == 2 })
	if got := v.BMC().GetPhase(); got != v1.BmcPhase_BMC_PHASE_STARTING {
		t.Errorf("phase = %v", got)
	}
	if v.Host() != nil {
		t.Errorf("a host out of nowhere: %v", v.Host())
	}
	volts, fan := v.Sensors()[0].Reading, v.Sensors()[1].Reading
	if volts.GetSensorId() != "P_12V" || volts.GetValue() != 12.1 || volts.GetHealth() != v1.Health_HEALTH_OK {
		t.Errorf("volts = %v", volts)
	}
	if !fan.GetUnavailable() || fan.GetValue() != 0 || fan.GetType() != v1.SensorType_SENSOR_TYPE_FAN_SPEED || fan.GetReason() != "no pulses" {
		t.Errorf("fan = %v", fan)
	}
	i := v.Sensors()[0].Info
	if l := i.GetLimits(); i.GetName() != "12 V" || !i.GetHostOnly() || l.GetLowerWarning() != 11 || l.GetUpperCritical() != 13 ||
		l.LowerCritical != nil || l.UpperWarning != nil {
		t.Errorf("info = %v", i)
	}

	pub.SetBMC(bmcstate.Status{State: bmcstate.Degraded, Problems: []bmcstate.Problem{{Part: "store", Critical: true}}})
	pub.SetHost(hostpower.Status{Power: bmcdev.PoweringOn, Fault: true, Cause: "test"}, []bmcdev.PowerAction{bmcdev.ActionOn, bmcdev.ActionNMI})
	rs.set(0, sensor.Critical, 9)
	eventually(t, "the changes", func() bool {
		return v.BMC().GetPhase() == v1.BmcPhase_BMC_PHASE_DEGRADED && v.Host() != nil &&
			v.Sensors()[0].Reading.GetHealth() == v1.Health_HEALTH_CRITICAL
	})
	rs.set(0, sensor.Asleep, 0)
	eventually(t, "the sensor asleep", func() bool { return v.Sensors()[0].Reading.GetUnavailable() })
	if r := v.Sensors()[0].Reading; r.GetReason() != sensor.ErrAsleep.Error() || busview.SensorHealth(v.Sensors()[:1]) != v1.Health_HEALTH_OK {
		t.Errorf("asleep = %v", r)
	}
	if ps := v.BMC().GetProblems(); len(ps) != 1 || ps[0].GetPart() != "store" || ps[0].GetSeverity() != v1.Health_HEALTH_CRITICAL {
		t.Errorf("problems = %v", ps)
	}
	if h := v.Host(); h.GetPowerState() != v1.PowerState_POWER_STATE_POWERING_ON || !h.GetFault() || h.GetCause() != "test" ||
		!slices.Equal(busview.Actions(h), []bmcdev.PowerAction{bmcdev.ActionOn, bmcdev.ActionNMI}) {
		t.Errorf("host = %v", h)
	}
}

func TestViewBeforePublisher(t *testing.T) {
	p := plane(t)
	v := view(t, p, "reader", 0)
	time.Sleep(50 * time.Millisecond)
	if v.BMC() != nil || v.Host() != nil || len(v.Sensors()) != 0 {
		t.Error("a view knows something without a publisher")
	}
	pub := publisher(t, p, busview.PublisherConfig{})
	pub.SetBMC(bmcstate.Status{State: bmcstate.Ready})
	run(t, pub.Run)
	eventually(t, "the state", func() bool { return v.BMC().GetPhase() == v1.BmcPhase_BMC_PHASE_READY })
}

func TestOldValues(t *testing.T) {
	p := plane(t)
	rs := &readings{r: []sensor.Reading{{Sensor: &sensor.Sensor{ID: "T1", Unit: sensor.Celsius}, State: sensor.OK, Value: 40}}}
	pub := publisher(t, p, busview.PublisherConfig{Sensors: rs.get, Repeat: 50 * time.Millisecond})
	pub.SetBMC(bmcstate.Status{State: bmcstate.Ready})
	pub.SetHost(hostpower.Status{Power: bmcdev.PowerOn}, nil)
	stop := run(t, pub.Run)
	v := view(t, p, "reader", time.Second)
	eventually(t, "the states", func() bool { return v.BMC() != nil && v.Host() != nil && len(v.Sensors()) == 1 })

	// Without a change, only the repeats keep them fresh.
	time.Sleep(1200 * time.Millisecond)
	if v.BMC() == nil || v.Host() == nil || v.Sensors()[0].Reading.GetUnavailable() {
		t.Error("states got old although they are repeated")
	}
	stop()
	eventually(t, "the states get old", func() bool { return v.BMC() == nil && v.Host() == nil })
	if s := v.Sensors()[0].Reading; !s.GetUnavailable() || s.GetValue() != 0 || s.GetSensorId() != "T1" {
		t.Errorf("an old reading = %v", s)
	}
}

func TestPowerRequests(t *testing.T) {
	p := plane(t)
	var got bmcdev.PowerRequest
	var answer error
	pub := publisher(t, p, busview.PublisherConfig{
		Power: func(_ context.Context, r bmcdev.PowerRequest) error { got = r; return answer },
	})
	run(t, pub.Run)
	v := view(t, p, "redfish", 0, busview.CapPower)
	eventually(t, "the publisher answers", func() bool {
		return v.RequestPower(t.Context(), bmcdev.PowerRequest{Action: bmcdev.ActionOn, Actor: "admin"}) == nil
	})

	for _, a := range []bmcdev.PowerAction{
		bmcdev.ActionOn, bmcdev.ActionGracefulOff, bmcdev.ActionForceOff,
		bmcdev.ActionReset, bmcdev.ActionCycle, bmcdev.ActionNMI,
	} {
		want := bmcdev.PowerRequest{Action: a, Actor: "admin", Source: "redfish"}
		if err := v.RequestPower(t.Context(), want); err != nil || got != want {
			t.Errorf("%v: err = %v, arrived %+v", a, err, got)
		}
	}
	for _, want := range []error{bmcdev.ErrPowerBusy, bmcdev.ErrPowerState, bmcdev.ErrPowerUnsupported} {
		answer = want
		err := v.RequestPower(t.Context(), bmcdev.PowerRequest{Action: bmcdev.ActionOn, Actor: "admin"})
		if !errors.Is(err, want) || err.Error() != want.Error() {
			t.Errorf("err = %v, want %v", err, want)
		}
	}
	answer = errors.New("stuck")
	if err := v.RequestPower(t.Context(), bmcdev.PowerRequest{Action: bmcdev.ActionOn, Actor: "admin"}); err == nil || err.Error() != "stuck" {
		t.Errorf("err = %v", err)
	}
	if err := v.RequestPower(t.Context(), bmcdev.PowerRequest{Action: 99}); !errors.Is(err, bmcdev.ErrPowerUnsupported) {
		t.Errorf("unknown action: %v", err)
	}
}

func TestRestart(t *testing.T) {
	p := plane(t)
	var got bmcstate.Reason
	var answer error
	pub := publisher(t, p, busview.PublisherConfig{
		Restart: func(r bmcstate.Reason) error { got = r; return answer },
	})
	run(t, pub.Run)
	v := view(t, p, "redfish", 0, busview.CapRestart)
	eventually(t, "a restart", func() bool { return v.Restart(t.Context(), "admin", "10.0.0.1") == nil })
	if got.Actor != "admin" {
		t.Errorf("reason = %+v", got)
	}
	if err := v.Restart(t.Context(), "", "10.0.0.1"); err == nil {
		t.Error("accepted without an account")
	}
	answer = bmcstate.ErrUpdating
	if err := v.Restart(t.Context(), "admin", ""); !errors.Is(err, bmcstate.ErrUpdating) || !busview.Refused(err) {
		t.Errorf("err = %v", err)
	}
}

func TestLocation(t *testing.T) {
	p := plane(t)
	var got string
	var pub *busview.Publisher
	pub = publisher(t, p, busview.PublisherConfig{
		Location: func(on bool, account, source string) error {
			got = account + " " + source
			pub.SetLocation(on)
			return nil
		},
	})
	run(t, pub.Run)
	v := view(t, p, "redfish", 0, busview.CapLocation)
	eventually(t, "the LED is on", func() bool { return v.SetLocation(t.Context(), true, "admin", "ssh") == nil })
	eventually(t, "everybody knows", func() bool { return v.Indicators().GetLocationActive() })
	if got != "admin ssh" {
		t.Errorf("asked by %q", got)
	}
	other := view(t, p, "reader", 0)
	eventually(t, "a new view knows too", func() bool { return other.Indicators().GetLocationActive() })
}

func TestNoLocation(t *testing.T) {
	p := plane(t)
	run(t, publisher(t, p, busview.PublisherConfig{}).Run)
	v := view(t, p, "redfish", 0, busview.CapLocation)
	eventually(t, "the refusal", func() bool { return errors.Is(v.SetLocation(t.Context(), true, "admin", "ssh"), busview.ErrNoLocation) })
	if v.Indicators() != nil {
		t.Error("an LED that is not there has a state")
	}
}

// TestOnlyWhatIsGranted has a connection that may only read try the rest.
func TestOnlyWhatIsGranted(t *testing.T) {
	p := plane(t)
	asked := make(chan struct{}, 10)
	pub := publisher(t, p, busview.PublisherConfig{
		Power:   func(context.Context, bmcdev.PowerRequest) error { asked <- struct{}{}; return nil },
		Restart: func(bmcstate.Reason) error { asked <- struct{}{}; return nil },
	})
	pub.SetHost(hostpower.Status{Power: bmcdev.PowerOff}, nil)
	run(t, pub.Run)
	v := view(t, p, "reader", 0)
	eventually(t, "the state", func() bool { return v.Host() != nil })

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := v.RequestPower(ctx, bmcdev.PowerRequest{Action: bmcdev.ActionOn, Actor: "x"}); err == nil {
		t.Error("a reader switched the host")
	}
	if err := v.Restart(ctx, "x", ""); err == nil || busview.Refused(err) {
		t.Errorf("a restart by a reader: %v", err)
	}
	// Nor may it claim a state.
	forger := connect(t, p, "forger", busview.CapRead)
	forged, err := (&v1.HostState{PowerState: v1.PowerState_POWER_STATE_ON}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	_ = forger.Publish("kyanite.local."+device+".host.state", forged)
	_ = forger.NATS().Flush()
	if err := forger.NATS().LastError(); !errors.Is(err, nats.ErrPermissionViolation) {
		t.Errorf("publish by a reader: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := v.Host().GetPowerState(); got != v1.PowerState_POWER_STATE_OFF {
		t.Errorf("the forged state arrived: %v", got)
	}
	if len(asked) != 0 {
		t.Error("a request without the capability arrived")
	}
}

func TestNoBus(t *testing.T) {
	var v *busview.View
	if v.BMC() != nil || v.Host() != nil || v.Sensors() != nil || v.Indicators() != nil {
		t.Error("a view without a bus knows something")
	}
	for _, err := range []error{v.SetLocation(t.Context(), true, "admin", ""), v.Restart(t.Context(), "admin", ""), v.RequestPower(t.Context(), bmcdev.PowerRequest{Action: bmcdev.ActionOn})} {
		if !errors.Is(err, busview.ErrNoBus) || busview.Refused(err) {
			t.Errorf("err = %v", err)
		}
	}
}

func TestConfig(t *testing.T) {
	conn := &bus.Conn{}
	for name, dev := range map[string]string{"empty": "", "dot": "bmc.example", "wildcard": "*"} {
		if _, err := busview.NewView(busview.ViewConfig{Conn: conn, Device: dev}); !errors.Is(err, busview.ErrConfig) {
			t.Errorf("view, %s: %v", name, err)
		}
		if _, err := busview.NewPublisher(busview.PublisherConfig{Conn: conn, Device: dev}); !errors.Is(err, busview.ErrConfig) {
			t.Errorf("publisher, %s: %v", name, err)
		}
	}
	if _, err := busview.NewView(busview.ViewConfig{Device: device}); !errors.Is(err, busview.ErrConfig) {
		t.Errorf("no connection: %v", err)
	}
}

func TestFans(t *testing.T) {
	p := plane(t)
	var mu sync.Mutex
	fans := []control.FanStatus{{Name: "CPU_FAN", Duty: 100, RPM: 9000, Curve: 44, Reason: control.Held}}
	pub := publisher(t, p, busview.PublisherConfig{Repeat: time.Hour, Fans: func() []control.FanStatus {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(fans)
	}})
	run(t, pub.Run)
	v := view(t, p, "reader", 0)
	eventually(t, "the fan", func() bool { return len(v.Fans()) == 1 })
	f := v.Fans()[0]
	if !f.GetReleased() || f.DutyPercent != nil || f.GetCurvePercent() != 44 || f.GetRpm() != 9000 || f.GetReason() == "" || f.GetHealth() != v1.Health_HEALTH_OK {
		t.Errorf("held = %v", f)
	}
	set := func(s control.FanStatus) {
		mu.Lock()
		defer mu.Unlock()
		fans[0] = s
	}
	set(control.FanStatus{Name: "CPU_FAN", Duty: 50, RPM: 4500, Curve: 50})
	eventually(t, "the duty", func() bool { return v.Fans()[0].GetDutyPercent() == 50 && !v.Fans()[0].GetReleased() })
	for reason, want := range map[control.Reason]v1.Health{
		control.HostOff: v1.Health_HEALTH_OK, control.NoInput: v1.Health_HEALTH_WARNING, control.Stalled: v1.Health_HEALTH_CRITICAL,
	} {
		set(control.FanStatus{Name: "CPU_FAN", Duty: 100, Reason: reason})
		eventually(t, reason.String(), func() bool {
			return v.Fans()[0].GetReason() == reason.String() && busview.FanHealth(v.Fans()) == want
		})
	}
}
