// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package hostpower follows and switches the power of the host.
//
// A [Machine] owns the state of the host. It looks at the power good input,
// presses the buttons through a [Driver], and is the only one that does: all
// others send it a request with [Machine.RequestPower] or read [Machine.Status].
//
//	unknown       the input was not read yet, or cannot be read
//	off, on       what the input says
//	powering on   the button was pressed, power good is missing
//	shutting down the operating system was asked to
//	forcing off   the button is held
//	pause         the off time of a power cycle
//	fault         the last action did not do what it should
//
// The input decides at every step, not the plan: a press means something else
// when the host is in the other state.
package hostpower

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/core/fsm"
)

// ErrConfig reports an unusable [Config].
var ErrConfig = errors.New("hostpower: invalid config")

// How often and how far apart Run tries to let go of a button when it ends.
const (
	releaseTries = 20
	releasePause = 50 * time.Millisecond
)

// Driver is the wiring to the host. The machine calls it from one goroutine,
// and never presses two buttons at once.
type Driver interface {
	// PowerGood reports whether the supplies of the host are up.
	PowerGood() (bool, error)
	// Buttons returns the buttons that can be pressed.
	Buttons() []bmcdev.Button
	// Press presses a button until Release. It fails without an effect if the
	// button is already held at the front panel.
	Press(b bmcdev.Button) error
	// Release lets go of the button. It is called again if it fails.
	Release(b bmcdev.Button) error
}

// Panel is a [Driver] that sees the buttons of the front panel.
type Panel interface {
	// Held reports whether somebody holds the button of the panel down.
	Held(b bmcdev.Button) (bool, error)
}

// Announcer is a [Driver] with a line that tells the host that the BMC is ready
// for it. The firmware of the host may wait for that.
type Announcer interface {
	// Announce sets the line.
	Announce(ready bool) error
}

// Timing is how long the buttons are pressed and what the host gets to react.
type Timing struct {
	// On, Soft, Reset and NMI are the lengths of the presses.
	On, Soft, Reset, NMI time.Duration
	// Force is the longest press of the power button to cut the power. It ends
	// ForceTail after the host went off.
	Force, ForceTail time.Duration
	// Rise is how long the host may take to come up.
	Rise time.Duration
	// Shutdown is how long the operating system may take to shut down.
	Shutdown time.Duration
	// Pause is how long a power cycle leaves the host off.
	Pause time.Duration
	// Poll is the time between two looks at the input, Hold the one while a
	// button is pressed.
	Poll, Hold time.Duration
	// Settle is how long the input has to keep a new level.
	Settle time.Duration
}

// DefaultTiming returns the times that suit a server board with an ATX style
// power button.
func DefaultTiming() Timing {
	return Timing{
		On: 500 * time.Millisecond, Soft: 100 * time.Millisecond,
		Reset: 500 * time.Millisecond, NMI: 100 * time.Millisecond,
		Force: 6 * time.Second, ForceTail: 100 * time.Millisecond,
		Rise: 5 * time.Second, Shutdown: 5 * time.Minute, Pause: 5 * time.Second,
		Poll: 100 * time.Millisecond, Hold: 10 * time.Millisecond, Settle: 10 * time.Millisecond,
	}
}

// Config configures a [Machine].
type Config struct {
	Driver Driver
	// Timing is filled from [DefaultTiming] where it is zero.
	Timing Timing
	// PanelLocked refuses every request of the front panel.
	PanelLocked bool
	// Changed is told about every new status, from the goroutine of the
	// machine. It must neither block nor call the machine.
	Changed func(Status)
	// Log receives the changes and the requests. The default is the default
	// logger.
	Log *slog.Logger
}

// DefaultConfig returns the default times. Driver has to be set.
func DefaultConfig() Config { return Config{Timing: DefaultTiming()} }

// Normalize fills defaults and reports whether the configuration is usable.
func (c *Config) Normalize() error {
	if c.Driver == nil {
		return fmt.Errorf("%w: no driver", ErrConfig)
	}
	def, t := DefaultTiming(), &c.Timing
	for _, d := range []struct {
		v   *time.Duration
		def time.Duration
	}{
		{&t.On, def.On},
		{&t.Soft, def.Soft},
		{&t.Reset, def.Reset},
		{&t.NMI, def.NMI},
		{&t.Force, def.Force},
		{&t.ForceTail, def.ForceTail},
		{&t.Rise, def.Rise},
		{&t.Shutdown, def.Shutdown},
		{&t.Pause, def.Pause},
		{&t.Poll, def.Poll},
		{&t.Hold, def.Hold},
		{&t.Settle, def.Settle},
	} {
		if *d.v < 0 {
			return fmt.Errorf("%w: negative time", ErrConfig)
		}
		if *d.v == 0 {
			*d.v = d.def
		}
	}
	if t.Rise <= t.On || t.Shutdown <= t.Soft {
		return fmt.Errorf("%w: a press takes longer than the host may take to react", ErrConfig)
	}
	if c.Changed == nil {
		c.Changed = func(Status) {}
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	return nil
}

// Status is the state of the host.
type Status struct {
	Power bmcdev.PowerState
	// PowerGood is what the input says. It is the one to ask whether the
	// supplies are up, and meaningless while Power is unknown.
	PowerGood bool
	// Fault says that the last action did not do what it should.
	Fault bool
	// Since is when the state began, and Cause why, for people.
	Since time.Time
	Cause string
}

// Machine is the state machine of the host.
type Machine struct {
	cfg      Config
	actions  []bmcdev.PowerAction
	requests chan call
	drains   chan chan struct{}

	alive atomic.Int64 // when Run last went round, in ns since start
	begin time.Time

	mu     sync.Mutex
	status Status

	// The rest belongs to the goroutine of Run.
	sm       *fsm.Instance[state, trigger, struct{}]
	good     bool  // the last level of the input, if known
	inputErr error // why it is unknown
	op       *operation
	pressed  bmcdev.Button // 0 for none
	release  time.Time
	stuck    bool       // Release failed, which was logged
	push     *operation // set while the front panel holds the power button
	pushed   time.Time  // when it last did
	draining bool
	drained  []chan struct{}
	changes  changeLog
}

type call struct {
	req    bmcdev.PowerRequest
	answer chan error
}

// operation is an accepted request that is not finished.
type operation struct {
	bmcdev.PowerRequest
	from  bmcdev.PowerState
	start time.Time
}

// New returns a machine in the state that the input tells. It presses nothing.
func New(cfg Config) (*Machine, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	m := &Machine{
		cfg: cfg, actions: actions(cfg.Driver.Buttons()),
		requests: make(chan call), drains: make(chan chan struct{}),
		changes: changeLog{log: cfg.Log}, begin: time.Now(),
		status: Status{Since: time.Now(), Cause: "not read yet"},
	}
	table, err := m.table()
	if err != nil {
		return nil, err
	}
	m.sm = table.Instance()
	m.apply(context.Background(), m.read())
	return m, nil
}

// actions returns what can be done with the buttons.
func actions(buttons []bmcdev.Button) []bmcdev.PowerAction {
	var a []bmcdev.PowerAction
	for _, b := range buttons {
		switch b {
		case bmcdev.PowerButton:
			a = append(a, bmcdev.ActionOn, bmcdev.ActionGracefulOff, bmcdev.ActionForceOff, bmcdev.ActionCycle)
		case bmcdev.ResetButton:
			a = append(a, bmcdev.ActionReset)
		case bmcdev.NMIButton:
			a = append(a, bmcdev.ActionNMI)
		}
	}
	return a
}

// Status returns the state of the host.
func (m *Machine) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

// Power returns the power state of the host.
func (m *Machine) Power() bmcdev.PowerState { return m.Status().Power }

// Alive reports whether [Machine.Run] went round within d.
func (m *Machine) Alive(d time.Duration) bool {
	last := m.alive.Load()
	return last != 0 && time.Since(m.begin)-time.Duration(last) <= d
}

// PowerActions returns what [Machine.RequestPower] can do on this board, and
// nil if it can only watch.
func (m *Machine) PowerActions() []bmcdev.PowerAction {
	return append([]bmcdev.PowerAction(nil), m.actions...)
}

// RequestPower asks for an action. It returns once the request was accepted or
// refused, not once it is done. How it ended is in the log; the status only tells
// the state of the host, which a reset and an NMI do not change and which is off
// in the middle of a power cycle. A request for the state that the host is
// already in succeeds.
func (m *Machine) RequestPower(ctx context.Context, r bmcdev.PowerRequest) error {
	c := call{req: r, answer: make(chan error, 1)}
	select {
	case m.requests <- c:
		return <-c.answer
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Drain refuses all further requests and waits until no button is pressed. None
// is pressed after it: a power cycle ends where it is, with the host off. Call
// it before the BMC restarts.
func (m *Machine) Drain(ctx context.Context) error {
	done := make(chan struct{})
	select {
	case m.drains <- done:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Run follows the host and carries out the requests until ctx ends. It lets go
// of the button when it returns, also after a panic, and tries that for a second
// if the driver fails.
func (m *Machine) Run(ctx context.Context) error {
	m.announce(ctx, !m.draining)
	defer m.announce(ctx, false)
	defer func() {
		for range releaseTries {
			if m.letGo(ctx); m.pressed == 0 {
				return
			}
			time.Sleep(releasePause)
		}
	}()
	t := time.NewTimer(0)
	defer t.Stop()
	for {
		m.alive.Store(int64(time.Since(m.begin)))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case c := <-m.requests:
			c.answer <- m.handle(ctx, c.req, m.look(ctx))
		case done := <-m.drains:
			m.draining = true
			m.announce(ctx, false)
			m.drained = append(m.drained, done)
		case <-t.C:
			m.look(ctx)
		}
		m.fired(ctx, m.sm.Tick(ctx, time.Now()))
		m.hold(ctx)
		t.Reset(m.wait())
	}
}

// announce tells the host whether the BMC is ready for it. A host that is not told
// only starts later.
func (m *Machine) announce(ctx context.Context, ready bool) {
	a, ok := m.cfg.Driver.(Announcer)
	if !ok {
		return
	}
	if err := a.Announce(ready); err != nil {
		m.log(ctx, slog.LevelWarn, "tell the host whether the BMC is ready: "+err.Error())
	}
}

// wait returns how long the machine may sleep.
func (m *Machine) wait() time.Duration {
	d := m.cfg.Timing.Poll
	if m.pressed != 0 {
		d = max(0, min(m.cfg.Timing.Hold, time.Until(m.release)))
		if m.stuck || m.push != nil {
			d = m.cfg.Timing.Hold
		}
	}
	if at, ok := m.sm.NextDeadline(); ok {
		d = max(0, min(d, time.Until(at)))
	}
	return d
}

// reading is one look at the input.
type reading struct {
	good bool
	err  error
}

func (m *Machine) read() reading {
	good, err := m.cfg.Driver.PowerGood()
	return reading{good, err}
}

// known reports whether r is what the machine goes by already.
func (m *Machine) known(r reading) bool {
	if m.sm.State() == unknown {
		return r.err != nil && m.inputErr != nil
	}
	return r.err == nil && r.good == m.good
}

// look reads the input and follows it if it kept a new level. It reports false
// if the input is changing, and the machine goes by an old level.
func (m *Machine) look(ctx context.Context) (sure bool) {
	m.changes.flush(ctx, m.Power())
	r := m.read()
	if m.known(r) {
		return true
	}
	if !m.keeps(r) {
		return false
	}
	m.apply(ctx, r)
	return true
}

// keeps reports whether the input still reads r after the time to settle.
func (m *Machine) keeps(r reading) bool {
	time.Sleep(m.cfg.Timing.Settle)
	again := m.read()
	return again.good == r.good && (again.err != nil) == (r.err != nil)
}

func (m *Machine) apply(ctx context.Context, r reading) {
	if m.known(r) {
		return
	}
	m.good, m.inputErr = r.good && r.err == nil, r.err
	switch {
	case r.err != nil:
		m.fire(ctx, inputFailed)
	case r.good:
		m.fire(ctx, wentOn)
	default:
		m.fire(ctx, wentOff)
	}
}

// handle accepts or refuses a request, and logs which. sure is what
// [Machine.look] reported right before.
func (m *Machine) handle(ctx context.Context, r bmcdev.PowerRequest, sure bool) error {
	from := m.Power()
	accepted, err := m.start(ctx, r, sure)
	switch {
	case err != nil:
		m.audit(ctx, slog.LevelWarn, fmt.Sprintf("%s refused: %v", r.Action, err), r, from)
	case !accepted:
		m.audit(ctx, slog.LevelInfo, fmt.Sprintf("%s: no change, the host is %s", r.Action, m.Power()), r, from)
	}
	return err
}

// start begins an action. It reports false if there is nothing to do.
func (m *Machine) start(ctx context.Context, r bmcdev.PowerRequest, sure bool) (accepted bool, err error) {
	if r.Source == bmcdev.SourcePanel && m.cfg.PanelLocked {
		return false, bmcdev.ErrPanelLocked
	}
	if r.Action == bmcdev.ActionPush {
		return true, m.follow(ctx, r)
	}
	p, ok := m.plan(r.Action)
	switch {
	case !ok:
		return false, bmcdev.ErrPowerUnsupported
	case r.Actor == "":
		return false, errors.New("hostpower: a request without an actor")
	case m.sm.State() == unknown:
		return false, fmt.Errorf("%w: it is unknown", bmcdev.ErrPowerState)
	case m.draining || m.pressed != 0:
		return false, bmcdev.ErrPowerBusy
	case !sure:
		return false, fmt.Errorf("%w: it is changing", bmcdev.ErrPowerState)
	}
	waits := m.sm.IsIn(shuttingDown) || m.sm.IsIn(pause)
	if m.sm.IsIn(poweringOn) || m.sm.IsIn(forcingOff) || waits && r.Action != bmcdev.ActionForceOff {
		return false, bmcdev.ErrPowerBusy
	}

	if m.good != p.needs && !m.sm.IsIn(pause) {
		if !p.idempotent {
			return false, fmt.Errorf("%w: it is %s", bmcdev.ErrPowerState, m.Power())
		}
		m.fire(ctx, accept) // Ends a fault.
		return false, nil
	}
	if !m.sm.IsIn(pause) {
		if err := m.press(p.button, p.length); err != nil {
			return false, err
		}
	}
	m.finish(ctx, slog.LevelInfo, "replaced by "+r.Action.String())
	m.op = &operation{PowerRequest: r, from: m.Power(), start: time.Now()}
	m.audit(ctx, slog.LevelInfo, r.Action.String()+" accepted", r, m.op.from)
	if p.trigger != 0 {
		m.fire(ctx, p.trigger)
	} else {
		m.fire(ctx, accept)
	}
	return true, nil
}

// follow presses the power button until somebody lets go of the one of the front
// panel. What the host makes of it depends on how long that is, so it changes no
// state here.
func (m *Machine) follow(ctx context.Context, r bmcdev.PowerRequest) error {
	if _, ok := m.cfg.Driver.(Panel); !ok || r.Source != bmcdev.SourcePanel || !slices.Contains(m.cfg.Driver.Buttons(), bmcdev.PowerButton) {
		return bmcdev.ErrPowerUnsupported
	}
	if m.draining || m.pressed != 0 {
		return bmcdev.ErrPowerBusy
	}
	// A finger may be faster than the request.
	if err := m.press(bmcdev.PowerButton, m.cfg.Timing.Soft); err != nil {
		return err
	}
	m.push = &operation{PowerRequest: r, from: m.Power(), start: time.Now()}
	m.pushed = time.Now()
	m.audit(ctx, slog.LevelInfo, r.Action.String()+" pressed", r, m.push.from)
	return nil
}

// followed reports whether the button has to stay pressed for a finger. A drain
// does not wait for it: the panel gets its button back then.
func (m *Machine) followed() bool {
	p, ok := m.cfg.Driver.(Panel)
	if !ok || m.push == nil || m.draining {
		return false
	}
	held, err := p.Held(bmcdev.PowerButton)
	return held && err == nil
}

// plan is how an action is carried out.
type plan struct {
	button bmcdev.Button
	length time.Duration
	// needs is the level of the input that the action makes sense at. At the
	// other one an idempotent action has nothing to do.
	needs, idempotent bool
	trigger           trigger // 0 for a press that changes no state
}

func (m *Machine) plan(a bmcdev.PowerAction) (plan, bool) {
	t := m.cfg.Timing
	p, ok := map[bmcdev.PowerAction]plan{
		bmcdev.ActionOn:          {bmcdev.PowerButton, t.On, false, true, pressOn},
		bmcdev.ActionGracefulOff: {bmcdev.PowerButton, t.Soft, true, true, pressSoft},
		bmcdev.ActionForceOff:    {bmcdev.PowerButton, t.Force, true, true, pressHard},
		bmcdev.ActionCycle:       {bmcdev.PowerButton, t.Force, true, false, pressHard},
		bmcdev.ActionReset:       {bmcdev.ResetButton, t.Reset, true, false, 0},
		bmcdev.ActionNMI:         {bmcdev.NMIButton, t.NMI, true, false, 0},
	}[a]
	for _, can := range m.actions {
		if can == a {
			return p, ok
		}
	}
	return plan{}, false
}

func (m *Machine) press(b bmcdev.Button, d time.Duration) error {
	if err := m.cfg.Driver.Press(b); err != nil {
		return fmt.Errorf("press the button: %w", err)
	}
	m.pressed, m.release = b, time.Now().Add(d)
	return nil
}

// hold lets go of the button when its time is over, and ends a drain.
func (m *Machine) hold(ctx context.Context) {
	if m.draining && m.sm.IsIn(pause) {
		m.fire(ctx, pressHard)
	}
	if m.pressed != 0 && !time.Now().Before(m.release) && !m.followed() {
		m.letGo(ctx)
	}
	if m.pressed != 0 {
		return
	}
	for _, done := range m.drained {
		close(done)
	}
	m.drained = nil
}

func (m *Machine) letGo(ctx context.Context) {
	if m.pressed == 0 {
		return
	}
	if err := m.cfg.Driver.Release(m.pressed); err != nil {
		if !m.stuck {
			m.log(ctx, slog.LevelError, fmt.Sprintf("cannot release the button of the host: %v", err))
		}
		m.stuck = true
		return
	}
	m.pressed, m.stuck = 0, false
	if p := m.push; p != nil {
		m.push, m.pushed = nil, time.Now()
		m.audit(ctx, slog.LevelInfo, p.Action.String()+" released", p.PowerRequest, p.from, slog.Duration("took", time.Since(p.start)))
		return
	}
	if m.op != nil && (m.op.Action == bmcdev.ActionReset || m.op.Action == bmcdev.ActionNMI) {
		m.finish(ctx, slog.LevelInfo, "sent")
	}
}

// finish logs how the running action ended.
func (m *Machine) finish(ctx context.Context, level slog.Level, result string) {
	if m.op == nil {
		return
	}
	op := m.op
	m.op = nil
	m.audit(ctx, level, fmt.Sprintf("%s: %s", op.Action, result), op.PowerRequest, op.from,
		slog.Duration("took", time.Since(op.start)))
}
