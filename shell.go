// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"src.kyanite.computer/cairn/pkg/bmccmd"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/supervise"
)

var errNoRestart = errors.New("this board cannot restart its BMC yet")

// newShell makes a shell. Only the local one, on the serial console, manages the
// accounts: it asks for passwords there.
func (b *BMC) newShell(user string) (*console.Shell, error) {
	local := user == ""
	cfg := bmccmd.DefaultConfig()
	cfg.Cfg, cfg.Persistent = b.settings, b.kept
	cfg.Actor, cfg.Source = user, "ssh"
	if local {
		cfg.Actor, cfg.Source = "console", "serial console"
	}
	if b.cfg.Host.Lines != nil {
		cfg.Host = b.console
	}
	if b.indicators != nil {
		cfg.Indicators = b.console
	}
	cfg.Sections = []bmccmd.Section{
		bmccmd.System(b.systemInfo),
		bmccmd.State(b.console.BMC),
		bmccmd.Tree(func() supervise.Tree { return b.op.Tree() }),
	}
	if len(b.sensors) > 0 {
		cfg.Sections = append(cfg.Sections, bmccmd.Sensors(b.console.Sensors))
	}
	if len(b.loops) > 0 {
		cfg.Sections = append(cfg.Sections, bmccmd.Fans(b.console.Fans))
	}
	if b.hostTTY != nil {
		cfg.Sections = append(cfg.Sections, b.hostTTY.log(!local))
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
		cfg.Reset = func() { b.askRestart(b.console, cfg.Actor, cfg.Source) }
	}
	return bmccmd.NewShell(cfg)
}

func (b *BMC) systemInfo() bmccmd.SystemInfo {
	i := bmccmd.SystemInfo{Hostname: b.settings.Hostname(), Model: b.cfg.Board.Manufacturer + " " + b.cfg.Board.Model, Start: b.start}
	if b.cfg.Host.Lines != nil {
		i.Host, i.Panel = bmccmd.HostText(b.console.Host()), bmccmd.PanelText(b.console.Host())
	}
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
