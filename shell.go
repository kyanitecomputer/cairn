// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"errors"
	"fmt"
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
func (s *system) newShell(local bool) (*console.Shell, error) {
	cfg := bmccmd.DefaultConfig()
	cfg.Cfg, cfg.Persistent, cfg.Chassis = s.settings, s.kept, s.cfg.Host
	cfg.Sections = []bmccmd.Section{
		bmccmd.System(func() bmccmd.SystemInfo {
			return bmccmd.SystemInfo{Hostname: s.settings.Hostname(), Chassis: s.cfg.Host, Start: s.start}
		}),
		{Name: "state", Help: "state of the BMC and what is wrong", Text: func() string { return stateText(s.bmc.Status()) }},
		bmccmd.Tree(func() supervise.Tree { return s.op.Tree() }),
	}
	for _, p := range s.parts() {
		if p, ok := p.(Sections); ok {
			cfg.Sections = append(cfg.Sections, p.Sections()...)
		}
		if p, ok := p.(Commands); ok {
			cfg.Commands = append(cfg.Commands, p.Commands()...)
		}
	}
	if local {
		cfg.Commands = append(cfg.Commands, s.redfish.Commands()...)
	}
	if s.canRestart() {
		cfg.Reset = func() { s.restartNow("console") }
	}
	return bmccmd.NewShell(cfg)
}

// stateText renders the state of the BMC.
func stateText(st bmcstate.Status) string {
	var b strings.Builder
	fmt.Fprintf(&b, "BMC:         %s for %s", st.State, time.Since(st.Since).Round(time.Second))
	for _, p := range st.Problems {
		word := "warning"
		if p.Critical {
			word = "critical"
		}
		fmt.Fprintf(&b, "\n  %-10s %s: %s", p.Part, word, p.Text)
	}
	return b.String()
}
