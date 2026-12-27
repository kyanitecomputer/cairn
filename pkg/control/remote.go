// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package control

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"slices"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	schemav1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

const (
	protocolVersion = 1

	remoteTick = 20 * time.Millisecond // between two looks at the memory
	beat       = time.Second
	silence    = 3 * time.Second // without a heartbeat until the core counts as dead
	adoptTime  = time.Second     // for a core that ran before the main core did

	restarts      = 3 // of the auxiliary core within restartWindow
	restartWindow = 10 * time.Minute
)

// ErrCore is the error of an auxiliary core that does not do its work.
var ErrCore = errors.New("control: auxiliary core failed")

// Core is an auxiliary core with its firmware in memory.
type Core interface {
	// Name names the core for people, such as "ssp".
	Name() string
	// Memory is what it shares with the main core, [MemorySize] bytes.
	Memory() Memory
	// Start starts the firmware from its beginning.
	Start() error
	// Stop stops the core and brings the fans that it drives to full speed.
	// It is called again if it fails, and also for a core that stands still.
	Stop() error
}

// Remote is the loop on an auxiliary core. That core goes on without the main
// core, so [Remote.Run] first looks for one that still runs.
type Remote struct {
	cfg  Config
	core Core
	// Report is told when the auxiliary core fails, and with nil when it works
	// again. It may be nil, and must not be changed once Run was called.
	Report func(error)

	description []*schemav1.IpcEnvelope
	checksum    uint32
	kinds       uint32

	mu       sync.Mutex
	readings []Reading
	fans     []FanStatus
}

var _ Loop = (*Remote)(nil)

// NewRemote returns a loop that runs on core.
func NewRemote(cfg Config, core Core) (*Remote, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	if core == nil || core.Memory() == nil {
		return nil, fmt.Errorf("%w: no core", ErrConfig)
	}
	r := &Remote{cfg: cfg, core: core}
	if err := r.describe(); err != nil {
		return nil, err
	}
	r.forgetReadings()
	r.forgetFans()
	return r, nil
}

// describe builds the messages that describe the board.
func (r *Remote) describe() error {
	sum := crc32.NewIEEE()
	add := func(body proto.Message, m *schemav1.IpcEnvelope) error {
		b, err := proto.Marshal(body)
		if err != nil {
			return err
		}
		_, _ = sum.Write(b) // a hash does not fail
		r.description = append(r.description, m)
		return nil
	}
	var errs []error
	for i, s := range r.cfg.Sensors {
		r.kinds |= 1 << s.Kind
		m := &schemav1.ControlSensor{
			Index: uint32(i), Kind: schemav1.ControlSensorKind(s.Kind), Bus: s.Bus, Address: s.Address, Channel: s.Channel,
			Multiplier: s.Multiplier, Divisor: s.Divisor, Offset: s.Offset,
			IntervalMs: uint32(s.Interval / time.Millisecond), HostOnly: s.HostOnly,
		}
		errs = append(errs, add(m, &schemav1.IpcEnvelope{Payload: &schemav1.IpcEnvelope_ControlSensor{ControlSensor: m}}))
	}
	for i, f := range r.cfg.Fans {
		m := &schemav1.ControlFan{
			Index: uint32(i), Pwm: f.PWM, Tach: uint32(r.cfg.sensor(f.Tach)), Input: uint32(r.cfg.sensor(f.Input)),
			MinDutyPercent: uint32(f.MinDuty), Critical: f.Critical, Points: uint32(len(f.Curve)),
		}
		errs = append(errs, add(m, &schemav1.IpcEnvelope{Payload: &schemav1.IpcEnvelope_ControlFan{ControlFan: m}}))
		for j, p := range f.Curve {
			m := &schemav1.ControlCurvePoint{Fan: uint32(i), Index: uint32(j), Input: p.Temperature, DutyPercent: uint32(p.Duty)}
			errs = append(errs, add(m, &schemav1.IpcEnvelope{Payload: &schemav1.IpcEnvelope_ControlCurvePoint{ControlCurvePoint: m}}))
		}
	}
	r.checksum = checksum(sum.Sum32())
	r.description = append(r.description, &schemav1.IpcEnvelope{Payload: &schemav1.IpcEnvelope_ControlStart{ControlStart: &schemav1.ControlStart{
		Sensors: uint32(len(r.cfg.Sensors)), Fans: uint32(len(r.cfg.Fans)), Checksum: r.checksum,
	}}})
	return errors.Join(errs...)
}

// checksum returns what is sent for a sum: 0 means that there is no
// description.
func checksum(sum uint32) uint32 { return max(sum, 1) }

// forgetReadings drops all readings.
func (r *Remote) forgetReadings() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.readings = nil
	for _, s := range r.cfg.Sensors {
		r.readings = append(r.readings, Reading{Name: s.Name, Err: ErrNotRead})
	}
}

// forgetFans says that the fans are released, as they are while no core drives
// them.
func (r *Remote) forgetFans() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fans = nil
	for _, f := range r.cfg.Fans {
		r.fans = append(r.fans, FanStatus{Name: f.Name, Duty: fullSpeedDuty, Reason: Starting})
	}
}

// Run implements [Loop]. The auxiliary core goes on when it returns. After too
// many failures the core is left off until Run is called again.
func (r *Remote) Run(ctx context.Context) error {
	log := r.cfg.Log.With("core", r.core.Name())
	adopt := r.core.Memory().Load(0) == magic
	var failures []time.Time
	for {
		if !adopt {
			r.forgetReadings()
			if err := r.stop(ctx); err != nil {
				return err
			}
			r.forgetFans()
		}
		if len(failures) > restarts {
			log.Error("the auxiliary core fails again and again and stays off, the fans are at full speed")
			<-ctx.Done()
			return ctx.Err()
		}
		worked, err := r.session(ctx, adopt)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if adopt && !worked {
			log.Info("the auxiliary core does not go on from before, starting it", "err", err)
			adopt = false
			continue
		}
		adopt = false
		log.Error("the auxiliary core failed", "err", err)
		r.report(fmt.Errorf("%w: %s: %w", ErrCore, r.core.Name(), err))
		now := time.Now()
		failures = append(slices.DeleteFunc(failures, func(t time.Time) bool { return now.Sub(t) > restartWindow }), now)
	}
}

func (r *Remote) report(err error) {
	if r.Report != nil {
		r.Report(err)
	}
}

// stop stops the core. As long as that fails nobody knows what the fans do, so
// there is nothing better to do than to try again.
func (r *Remote) stop(ctx context.Context) error {
	for said := false; ; said = true {
		err := r.core.Stop()
		if err == nil {
			return nil
		}
		if !said {
			r.cfg.Log.Error("cannot stop the auxiliary core", "core", r.core.Name(), "err", err)
			r.report(fmt.Errorf("%w: %s: %w", ErrCore, r.core.Name(), err))
		}
		if err := sleep(ctx, beat); err != nil {
			return err
		}
	}
}

// session talks to the core until it fails or ctx ends, and returns whether the
// core did its work before. With adopt the core runs already, or not at all.
func (r *Remote) session(ctx context.Context, adopt bool) (worked bool, err error) {
	ring, patience := mainRings(r.core.Memory()), silence
	if adopt {
		if !ring.valid() {
			return false, errRing
		}
		patience = adoptTime
	} else {
		ring.clear()
		if err := r.core.Start(); err != nil {
			return false, fmt.Errorf("start: %w", err)
		}
	}
	hello, err := r.hello(ctx, ring, patience)
	if err != nil {
		return false, err
	}
	if err := r.accepts(hello); err != nil {
		return false, err
	}
	if hello.GetChecksum() != r.checksum {
		for _, m := range r.description {
			if err := r.push(ctx, ring, m); err != nil {
				return false, err
			}
		}
		if hello, err = r.hello(ctx, ring, silence); err != nil {
			return false, err
		}
		if hello.GetChecksum() != r.checksum {
			return false, errors.New("it refuses the description of the board")
		}
	}
	r.cfg.Log.Info("the auxiliary core works", "core", r.core.Name(), "chip", hello.GetChip(),
		"build", fmt.Sprintf("%08x", hello.GetBuild()), "adopted", adopt)
	r.report(nil)
	return true, r.follow(ctx, ring)
}

// accepts reports why the firmware cannot do what the board needs.
func (r *Remote) accepts(h *schemav1.ControlHello) error {
	switch {
	case h.GetVersion() != protocolVersion:
		return fmt.Errorf("it speaks version %d and not %d", h.GetVersion(), protocolVersion)
	case r.kinds&^h.GetSensorKinds() != 0:
		return fmt.Errorf("it cannot read all sensors, kinds %#x of %#x", h.GetSensorKinds(), r.kinds)
	case len(r.cfg.Sensors) > int(h.GetMaxSensors()) || len(r.cfg.Fans) > int(h.GetMaxFans()):
		return fmt.Errorf("it takes %d sensors and %d fans at most", h.GetMaxSensors(), h.GetMaxFans())
	}
	return nil
}

// hello says hello and waits for the answer. What else comes is dropped.
func (r *Remote) hello(ctx context.Context, ring *rings, patience time.Duration) (*schemav1.ControlHello, error) {
	// A core that was alone for a while has filled its ring, and needs room for
	// the answer.
	for {
		m, err := ring.receive()
		if err != nil {
			return nil, err
		}
		if m == nil {
			break
		}
	}
	// The position in the ring is a number that no earlier Hello had.
	seq, end := ring.mem.Load(ring.mine)+1, time.Now().Add(patience)
	m := &schemav1.IpcEnvelope{Seq: seq, Payload: &schemav1.IpcEnvelope_ControlHello{ControlHello: &schemav1.ControlHello{
		Version: protocolVersion, Checksum: r.checksum,
	}}}
	if err := r.push(ctx, ring, m); err != nil {
		return nil, err
	}
	for {
		m, err := ring.receive()
		switch {
		case err != nil:
			return nil, err
		case m == nil:
			if time.Now().After(end) {
				return nil, errors.New("it does not answer")
			}
			if err := sleep(ctx, remoteTick); err != nil {
				return nil, err
			}
		case m.GetControlHello() != nil && m.GetSeq() == seq:
			return m.GetControlHello(), nil
		}
	}
}

// push sends a message and waits for room if the ring is full.
func (r *Remote) push(ctx context.Context, ring *rings, m *schemav1.IpcEnvelope) error {
	for end := time.Now().Add(silence); ; {
		err := ring.send(m)
		if !errors.Is(err, errFull) || time.Now().After(end) {
			return err
		}
		if err := sleep(ctx, remoteTick); err != nil {
			return err
		}
	}
}

// follow takes over what the core tells, and tells it about the host.
func (r *Remote) follow(ctx context.Context, ring *rings) error {
	start := time.Now()
	heard, sent, hostOn, count := start, time.Time{}, false, uint32(0)
	for {
		for {
			m, err := ring.receive()
			if err != nil {
				return err
			}
			if m == nil {
				break
			}
			if b := m.GetControlHeartbeat(); b != nil {
				if b.GetLoop() == schemav1.ControlLoopState_CONTROL_LOOP_STATE_UNSPECIFIED {
					return errors.New("it has restarted by itself")
				}
				heard = time.Now()
			}
			r.take(m)
		}
		now := time.Now()
		if now.Sub(heard) > silence {
			return errors.New("it is silent")
		}
		if on := r.cfg.HostOn(); on != hostOn || now.Sub(sent) >= beat {
			hostOn, sent = on, now
			count++
			err := ring.send(&schemav1.IpcEnvelope{Payload: &schemav1.IpcEnvelope_ControlHeartbeat{ControlHeartbeat: &schemav1.ControlHeartbeat{
				Count: count, UptimeSeconds: uint32(now.Sub(start) / time.Second), HostOn: on,
			}}})
			// A core that no longer reads is found by its silence.
			if err != nil && !errors.Is(err, errFull) {
				return err
			}
		}
		if err := sleep(ctx, remoteTick); err != nil {
			return err
		}
	}
}

// take keeps a reading or the status of a fan. The ring is emptied every
// [remoteTick], so the time that a message spent in it does not count.
func (r *Remote) take(m *schemav1.IpcEnvelope) {
	if v := m.GetControlReading(); v != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		if v.GetIndex() >= uint32(len(r.readings)) {
			return
		}
		to := &r.readings[v.GetIndex()]
		to.Value, to.Time, to.Err = v.GetValue(), time.Now().Add(-time.Duration(v.GetAgeMs())*time.Millisecond), nil
		if !v.GetValid() {
			to.Err = ErrNotRead
		}
		return
	}
	f := m.GetControlFanStatus()
	if f == nil || f.GetIndex() >= uint32(len(r.cfg.Fans)) {
		return
	}
	desc := r.cfg.Fans[f.GetIndex()]
	next := FanStatus{Name: desc.Name, Duty: int(f.GetDutyPercent()), RPM: int(f.GetRpm()), Reason: Reason(f.GetReason())}
	if f.GetReleased() && next.Reason == 0 {
		next.Reason = Starting
	}
	r.mu.Lock()
	last, input := r.fans[f.GetIndex()], r.readings[r.cfg.sensor(desc.Input)]
	r.fans[f.GetIndex()] = next
	r.mu.Unlock()
	// Not under the lock, the logger may ask for the state.
	if next.Reason != last.Reason {
		logFan(r.cfg.Log, next, input)
	}
}

// Readings implements [Loop].
func (r *Remote) Readings() []Reading {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.readings)
}

// Fans implements [Loop].
func (r *Remote) Fans() []FanStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.fans)
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
