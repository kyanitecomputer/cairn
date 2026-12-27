// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"src.kyanite.computer/cairn/pkg/bmccmd"
	"src.kyanite.computer/cairn/pkg/bmcstate"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/supervise"
)

var errNoRestart = errors.New("this board cannot restart its BMC yet")

// newShell makes a shell. Only the local one, on the serial console, manages the
// accounts: it asks for passwords there.
func (b *BMC) newShell(local bool) (*console.Shell, error) {
	cfg := bmccmd.DefaultConfig()
	cfg.Cfg, cfg.Persistent, cfg.Chassis = b.settings, b.kept, b.cfg.Host
	cfg.Sections = []bmccmd.Section{
		bmccmd.System(b.systemInfo),
		{Name: "state", Help: "state of the BMC and what is wrong", Text: func() string { return stateText(b.bmc.Status()) }},
		bmccmd.Tree(func() supervise.Tree { return b.op.Tree() }),
	}
	if len(b.sensors) > 0 {
		cfg.Sections = append(cfg.Sections, bmccmd.Sensors(b.readings))
	}
	if b.feeder != nil {
		cfg.Commands = append(cfg.Commands, b.watchdogCommand())
	}
	for _, p := range b.parts() {
		if p, ok := p.(Sections); ok {
			cfg.Sections = append(cfg.Sections, p.Sections()...)
		}
		if p, ok := p.(Commands); ok {
			cfg.Commands = append(cfg.Commands, p.Commands()...)
		}
	}
	if local {
		cfg.Commands = append(cfg.Commands, b.redfish.Commands()...)
		cfg.Commands = append(cfg.Commands, b.labCommands()...)
	}
	if b.canRestart() {
		cfg.Reset = func() { b.restartNow("console") }
	}
	return bmccmd.NewShell(cfg)
}

func (b *BMC) systemInfo() bmccmd.SystemInfo {
	i := bmccmd.SystemInfo{Hostname: b.settings.Hostname(), Chassis: b.cfg.Host, Start: b.start}
	if v, ok := b.cfg.Platform.(Vitals); ok {
		i.Boot = v.Boot()
	}
	if p, ok := b.cfg.Platform.(Idler); ok {
		i.CPUIdle = p.CPUIdle
	}
	return i
}

// watchdogCommand implements wdt: the state of the watchdog and its feeder.
func (b *BMC) watchdogCommand() console.Command {
	return console.Command{
		Name: "wdt",
		Help: "wdt — watchdog status and what feeds it",
		Run: func([]string) (string, error) {
			t, st := b.cfg.Platform.Watchdog(), b.feeder.Stats()
			out := "watchdog: "
			if t, ok := t.(interface{ Remaining() time.Duration }); ok {
				out += t.Remaining().Round(time.Millisecond).String() + " left of "
			}
			out += fmt.Sprintf("%s, %d kicks, %d withheld", t.Timeout(), st.Kicks, st.Withheld)
			if st.Stalled {
				out += ", the supervisor loop stopped: no longer kicking"
			}
			if !st.LastKick.IsZero() {
				out += fmt.Sprintf(", last kick %s ago", time.Since(st.LastKick).Round(time.Millisecond))
			}
			return out, nil
		},
	}
}

// runShell runs the shell until ctx ends. The shell waits for a key whatever ctx
// says, so it is left behind then. A panic in it is passed on to the supervisor.
func runShell(ctx context.Context, sh *console.Shell, tty io.ReadWriter) error {
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		sh.Run(tty)
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case p := <-done:
		if p != nil {
			panic(p)
		}
		<-ctx.Done() // the input has ended, a new shell would end as well
		return ctx.Err()
	}
}

// stateText renders the state of the BMC.
func stateText(st bmcstate.Status) string {
	var out strings.Builder
	fmt.Fprintf(&out, "BMC:         %s for %s", st.State, time.Since(st.Since).Round(time.Second))
	for _, p := range st.Problems {
		word := "warning"
		if p.Critical {
			word = "critical"
		}
		fmt.Fprintf(&out, "\n  %-10s %s: %s", p.Part, word, p.Text)
	}
	return out.String()
}
