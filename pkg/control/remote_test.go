// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package control

import (
	"context"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	schemav1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

// words is shared memory.
type words [MemorySize / 4]atomic.Uint32

func (w *words) Load(o int) uint32     { return w[o/4].Load() }
func (w *words) Store(o int, v uint32) { w[o/4].Store(v) }

// aux is an auxiliary core whose firmware is written in Go. It drives the
// board with the same engine.
type aux struct {
	b   *board
	mem *words

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	starts  int
	version uint32
	noStart error
	deaf    bool // the next firmware does nothing
	lossy   bool // the next firmware loses a message
}

func newAux(b *board) *aux { return &aux{b: b, mem: new(words), version: protocolVersion} }

func (*aux) Name() string     { return "fake" }
func (a *aux) Memory() Memory { return a.mem }

func (a *aux) Start() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.noStart != nil {
		return a.noStart
	}
	a.starts++
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel, a.done = cancel, make(chan struct{})
	f := &firmware{
		aux: a, version: a.version, deaf: a.deaf, lossy: a.lossy,
		ring: &rings{mem: a.mem, mine: auxWords, his: mainWords, tx: slotStart + slots*slotSize, rx: slotStart},
	}
	go func() { defer close(a.done); f.run(ctx) }()
	return nil
}

func (a *aux) Stop() error {
	a.halt()
	return a.b.Release(0)
}

// halt stops the core and leaves the fan as it is.
func (a *aux) halt() {
	a.mu.Lock()
	cancel, done := a.cancel, a.done
	a.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (a *aux) started() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.starts
}

type firmware struct {
	aux         *aux
	ring        *rings
	version     uint32
	deaf, lossy bool

	next     Config
	sum      []byte
	checksum uint32
	e        *engine
	hostOn   bool
}

func (f *firmware) run(ctx context.Context) {
	if f.deaf {
		<-ctx.Done()
		return
	}
	var said time.Time
	for ctx.Err() == nil {
		for {
			m, err := f.ring.receive()
			if m == nil || err != nil {
				break
			}
			f.handle(m)
		}
		if f.e != nil {
			f.e.step(time.Now, f.hostOn)
		}
		if time.Since(said) >= time.Second {
			said = time.Now()
			f.tell()
		}
		_ = sleep(ctx, remoteTick)
	}
}

func (f *firmware) handle(m *schemav1.IpcEnvelope) {
	add := func(body proto.Message) {
		b, _ := proto.Marshal(body)
		f.sum = append(f.sum, b...)
	}
	switch p := m.GetPayload().(type) {
	case *schemav1.IpcEnvelope_ControlHello:
		f.next, f.sum = Config{HostOn: func() bool { return f.hostOn }, Log: slog.New(slog.DiscardHandler)}, nil
		_ = f.ring.send(&schemav1.IpcEnvelope{Seq: m.GetSeq(), Payload: &schemav1.IpcEnvelope_ControlHello{ControlHello: &schemav1.ControlHello{
			Version: f.version, Chip: 1, SensorKinds: 0x3e, MaxSensors: 8, MaxFans: 2, Checksum: f.checksum,
		}}})
	case *schemav1.IpcEnvelope_ControlSensor:
		if f.lossy {
			return
		}
		s := p.ControlSensor
		add(s)
		f.next.Sensors = append(f.next.Sensors, Sensor{
			Name: string(rune('a' + s.GetIndex())), Kind: Kind(s.GetKind()), Bus: s.GetBus(), Address: s.GetAddress(), Channel: s.GetChannel(),
			Multiplier: s.GetMultiplier(), Divisor: s.GetDivisor(), Offset: s.GetOffset(),
			Interval: time.Duration(s.GetIntervalMs()) * time.Millisecond, HostOnly: s.GetHostOnly(),
		})
	case *schemav1.IpcEnvelope_ControlFan:
		d := p.ControlFan
		add(d)
		f.next.Fans = append(f.next.Fans, Fan{
			Name: "fan", PWM: d.GetPwm(), Tach: string(rune('a' + d.GetTach())), Input: string(rune('a' + d.GetInput())),
			MinDuty: int(d.GetMinDutyPercent()), Critical: d.GetCritical(),
		})
	case *schemav1.IpcEnvelope_ControlCurvePoint:
		c := p.ControlCurvePoint
		add(c)
		fan := &f.next.Fans[c.GetFan()]
		fan.Curve = append(fan.Curve, Point{c.GetInput(), int(c.GetDutyPercent())})
	case *schemav1.IpcEnvelope_ControlStart:
		s := p.ControlStart
		if int(s.GetSensors()) != len(f.next.Sensors) || int(s.GetFans()) != len(f.next.Fans) ||
			s.GetChecksum() != checksum(crc32.ChecksumIEEE(f.sum)) || f.next.Normalize() != nil {
			return
		}
		cfg := f.next
		f.e, f.checksum = newEngine(&cfg, f.aux.b), s.GetChecksum()
	case *schemav1.IpcEnvelope_ControlHeartbeat:
		f.hostOn = p.ControlHeartbeat.GetHostOn()
	}
}

func (f *firmware) tell() {
	b := &schemav1.ControlHeartbeat{}
	if f.e != nil {
		b.Loop = schemav1.ControlLoopState_CONTROL_LOOP_STATE_CONTROLLED
		for i, r := range f.e.readings() {
			_ = f.ring.send(&schemav1.IpcEnvelope{Payload: &schemav1.IpcEnvelope_ControlReading{ControlReading: &schemav1.ControlReading{
				Index: uint32(i), Value: r.Value, AgeMs: uint32(time.Since(r.Time) / time.Millisecond), Valid: r.Err == nil,
			}}})
		}
		for i, s := range f.e.fanStatus() {
			if s.Reason != 0 {
				b.Loop = schemav1.ControlLoopState_CONTROL_LOOP_STATE_RELEASED
			}
			_ = f.ring.send(&schemav1.IpcEnvelope{Payload: &schemav1.IpcEnvelope_ControlFanStatus{ControlFanStatus: &schemav1.ControlFanStatus{
				Index: uint32(i), DutyPercent: uint32(s.Duty), Rpm: uint32(s.RPM), Released: s.Reason != 0,
				Reason: schemav1.ControlReleaseReason(s.Reason),
			}}})
		}
	}
	_ = f.ring.send(&schemav1.IpcEnvelope{Payload: &schemav1.IpcEnvelope_ControlHeartbeat{ControlHeartbeat: b}})
}

// remote runs f with a loop on an auxiliary core that follows its curve.
func remote(t *testing.T, f func(t *testing.T, b *board, a *aux, r *Remote, reports func() []error)) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard()
		r, a := newRemote(t, b)
		var mu sync.Mutex
		var said []error
		r.Report = func(err error) { mu.Lock(); defer mu.Unlock(); said = append(said, err) }
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); _ = r.Run(ctx) }()
		f(t, b, a, r, func() []error { mu.Lock(); defer mu.Unlock(); return append([]error(nil), said...) })
		cancel()
		<-done
	})
}

func TestCoreIsStartedAgain(t *testing.T) {
	remote(t, func(t *testing.T, b *board, a *aux, r *Remote, reports func() []error) {
		status(t, b, r, 40*time.Second, 0, 30)
		a.halt()
		status(t, b, r, 5*time.Second, Starting, 100)
		status(t, b, r, 40*time.Second, 0, 30)
		if got := reports(); len(got) != 3 || got[0] != nil || !errors.Is(got[1], ErrCore) || got[2] != nil {
			t.Errorf("reports = %v", got)
		}
	})
}

func TestCoreStaysOff(t *testing.T) {
	remote(t, func(t *testing.T, b *board, a *aux, r *Remote, _ func() []error) {
		status(t, b, r, 40*time.Second, 0, 30)
		a.mu.Lock()
		a.deaf = true
		a.mu.Unlock()
		a.halt()
		status(t, b, r, 5*time.Minute, Starting, 100)
		if got := a.started(); got != 1+restarts {
			t.Errorf("started %d times", got)
		}
	})
}

func TestCoreCannotDoIt(t *testing.T) {
	for name, spoil := range map[string]func(*aux){
		"version":     func(a *aux) { a.version = 2 },
		"description": func(a *aux) { a.lossy = true },
		"start":       func(a *aux) { a.noStart = errBroken },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBoard()
				r, a := newRemote(t, b)
				spoil(a)
				var last error
				r.Report = func(err error) { last = err }
				ctx, cancel := context.WithCancel(t.Context())
				go func() { _ = r.Run(ctx) }()
				status(t, b, r, time.Minute, Starting, 100)
				if !errors.Is(last, ErrCore) {
					t.Errorf("reported %v", last)
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}

// The loop on the auxiliary core does not notice that the main core restarts.
func TestMainCoreRestarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard()
		first, a := newRemote(t, b)
		ctx, cancel := context.WithCancel(t.Context())
		go func() { _ = first.Run(ctx) }()
		status(t, b, first, 40*time.Second, 0, 30)
		cancel()
		time.Sleep(time.Minute) // the ring to the main core fills up
		if b.speed() != 30 {
			t.Fatalf("the fan is at %d %% while the main core restarts", b.speed())
		}
		b.set(func(b *board) { b.releases = 0 })

		run := func(edit func(*Config)) *Remote {
			cfg := b.config(t)
			edit(&cfg)
			r, err := NewRemote(cfg, a)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel = context.WithCancel(t.Context())
			go func() { _ = r.Run(ctx) }()
			return r
		}
		r := run(func(*Config) {})
		status(t, b, r, 3*time.Second, 0, 30)
		if a.started() != 1 || b.releases != 0 {
			t.Errorf("started %d times, released the fan %d times", a.started(), b.releases)
		}
		cancel()
		synctest.Wait()

		// An update of the main core may bring another curve.
		r = run(func(c *Config) { c.Fans[0].MinDuty = 45 })
		status(t, b, r, 40*time.Second, 0, 45)
		if a.started() != 1 {
			t.Errorf("started %d times", a.started())
		}
		cancel()
		synctest.Wait()
	})
}

func TestAdoptedCoreFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBoard()
		first, a := newRemote(t, b)
		ctx, cancel := context.WithCancel(t.Context())
		go func() { _ = first.Run(ctx) }()
		status(t, b, first, 40*time.Second, 0, 30)
		cancel()
		synctest.Wait()

		r, err := NewRemote(b.config(t), a)
		if err != nil {
			t.Fatal(err)
		}
		var reports []error
		r.Report = func(err error) { reports = append(reports, err) }
		ctx, cancel = context.WithCancel(t.Context())
		go func() { _ = r.Run(ctx) }()
		status(t, b, r, 3*time.Second, 0, 30)
		a.mu.Lock()
		a.deaf = true
		a.mu.Unlock()
		a.halt()
		status(t, b, r, time.Minute, Starting, 100)
		if len(reports) < 2 || reports[0] != nil || !errors.Is(reports[1], ErrCore) {
			t.Errorf("reports = %v", reports)
		}
		if got := a.started(); got != 1+restarts {
			t.Errorf("started %d times", got)
		}
		cancel()
		synctest.Wait()
	})
}

func TestIndexOutOfRange(t *testing.T) {
	r, _ := newRemote(t, newBoard())
	for _, i := range []uint32{3, 1 << 31, 1<<32 - 1} {
		r.take(&schemav1.IpcEnvelope{Payload: &schemav1.IpcEnvelope_ControlReading{ControlReading: &schemav1.ControlReading{Index: i}}})
		r.take(&schemav1.IpcEnvelope{Payload: &schemav1.IpcEnvelope_ControlFanStatus{ControlFanStatus: &schemav1.ControlFanStatus{Index: i}}})
	}
}

func TestDamagedMemory(t *testing.T) {
	remote(t, func(t *testing.T, b *board, a *aux, r *Remote, _ func() []error) {
		status(t, b, r, 40*time.Second, 0, 30)
		a.halt()
		a.mem.Store(auxWords, a.mem.Load(auxWords)+1000)
		status(t, b, r, time.Second, Starting, 100)
		status(t, b, r, 40*time.Second, 0, 30)
	})
}

func TestRingsWrapAround(t *testing.T) {
	mem := new(words)
	m := mainRings(mem)
	a := &rings{mem: mem, mine: auxWords, his: mainWords, tx: m.rx, rx: m.tx}
	m.clear()
	for _, o := range []int{mainWords, auxWords + 4} {
		mem.Store(o, 1<<32-5)
	}
	seq := uint32(0)
	for range 3 {
		for range slots {
			seq++
			if err := m.send(&schemav1.IpcEnvelope{Seq: seq}); err != nil {
				t.Fatal(err)
			}
		}
		if err := m.send(&schemav1.IpcEnvelope{Seq: 1}); !errors.Is(err, errFull) {
			t.Fatalf("one too many: %v", err)
		}
		for i := range uint32(slots) {
			if got, err := a.receive(); err != nil || got.GetSeq() != seq-slots+1+i {
				t.Fatalf("got %v, %v", got, err)
			}
		}
		if got, err := a.receive(); got != nil || err != nil {
			t.Fatalf("from an empty ring: %v, %v", got, err)
		}
	}
}

// The firmware of the auxiliary cores encodes by hand. testdata/messages.txt
// holds what both sides have to agree on, and is the same file in mcu-runtime.
func TestGoldenMessages(t *testing.T) {
	file, err := os.ReadFile("testdata/messages.txt")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for line := range strings.Lines(string(file)) {
		want, text, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		m := new(schemav1.IpcEnvelope)
		if err := protojson.Unmarshal([]byte(text), m); err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		b, err := proto.Marshal(m)
		if err != nil || hex.EncodeToString(b) != want {
			t.Errorf("%s\n is %x\nnot %s, %v", text, b, want, err)
		}
		if len(b) > maxFrame {
			t.Errorf("%s takes %d bytes", text, len(b))
		}
		kinds[string(m.ProtoReflect().WhichOneof(m.ProtoReflect().Descriptor().Oneofs().Get(0)).Name())] = true
	}
	for f := range strings.FieldsSeq("hello heartbeat sensor fan curve_point start reading fan_status") {
		if !kinds["control_"+f] {
			t.Errorf("no message %s", f)
		}
	}
}
