// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package bmccmd is the console of the Cairn BMC that does not depend on the
// board: the shell with its prompt, and the commands show, config and power.
// A target adds its own commands, such as the ones that manage the accounts,
// and the sections of show that only it can fill.
package bmccmd

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"src.kyanite.computer/cairn/pkg/buildinfo"
	"src.kyanite.computer/cairn/pkg/busview"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/configcmd"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/supervise"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

// ErrNoConfig is returned by [Config.Normalize] for a configuration without
// the system configuration.
var ErrNoConfig = errors.New("bmccmd: no system configuration")

// Config configures the console of a target.
type Config struct {
	// Cfg is the system configuration the config command edits.
	Cfg *config.Manager
	// Persistent says whether a saved configuration survives a restart.
	Persistent bool
	// Host is what the power command shows and switches. Without one there is
	// no such command.
	Host Host
	// Indicators is what the identify command switches. Without them there is
	// no such command.
	Indicators Indicators
	// Actor is who uses this console and Source the way to it, such as "ssh".
	// Both are for the log.
	Actor, Source string
	// Sections are the topics of the show command, in the order that its
	// help lists them.
	Sections []Section
	// Commands are the commands of the target.
	Commands []console.Command
	// Reset restarts the BMC for the reboot command; it does not return.
	Reset func()
}

// DefaultConfig returns a configuration with the defaults, for the caller to
// fill in the system configuration.
func DefaultConfig() Config {
	var c Config
	_ = c.Normalize()
	return c
}

// Normalize fills unset fields with their defaults and reports whether the
// configuration is usable.
func (c *Config) Normalize() error {
	if c.Cfg == nil {
		return ErrNoConfig
	}
	return nil
}

// NewShell builds a console shell from cfg. Each call returns an independent
// shell, with its own line-editing and history state.
func NewShell(cfg Config) (*console.Shell, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	cmds := []console.Command{
		Show(cfg.Sections...),
		configcmd.Command(cfg.Cfg.NewEditor(), configcmd.Options{Persistent: cfg.Persistent}),
	}
	if cfg.Host != nil {
		cmds = append(cmds, Power(cfg.Host, cfg.Actor, cfg.Source))
	}
	if cfg.Indicators != nil {
		cmds = append(cmds, Identify(cfg.Indicators, cfg.Actor, cfg.Source))
	}
	return console.New(console.Config{
		Prompt:   "cairn# ",
		Banner:   "Cairn BMC console",
		Commands: append(cmds, cfg.Commands...),
		Reset:    cfg.Reset,
	}), nil
}

// Section is one topic of the show command.
type Section struct {
	// Name is the word that selects the section.
	Name string
	// Alias is a shorter word for it, if any.
	Alias string
	// Help says what the section shows, in a few words.
	Help string
	// Text renders the section.
	Text func() string
}

// Show returns the show command, with a section per topic.
func Show(sections ...Section) console.Command {
	names := make([]string, len(sections))
	helps := make([]string, len(sections))
	for i, s := range sections {
		names[i], helps[i] = s.Name, s.Help
	}
	list := strings.Join(names, "|")
	usage := "usage: show " + list
	return console.Command{
		Name: "show",
		Help: "show " + list + " — " + strings.Join(helps, ", "),
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return names
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			if len(args) == 1 {
				for _, s := range sections {
					if args[0] == s.Name || s.Alias != "" && args[0] == s.Alias {
						return s.Text(), nil
					}
				}
			}
			return usage, nil
		},
	}
}

// SystemInfo is what the system section tells of the BMC.
type SystemInfo struct {
	Hostname string
	Model    string
	// Host is the power of the host, empty without one, and Panel who handles
	// the buttons of its front panel, empty if nobody knows.
	Host, Panel string
	// Boot says which boot this is and why the BMC started.
	Boot string
	// Start is when the BMC started, for the uptime.
	Start time.Time
	// CPUIdle is how long the CPU was idle, if the platform counts it.
	CPUIdle func() time.Duration
}

// System returns the section that shows the system: name, board, host, boot,
// uptime and memory. info is called when the section is shown.
func System(info func() SystemInfo) Section {
	return Section{
		Name:  "system",
		Alias: "sys",
		Help:  "system info (hostname, uptime, memory)",
		Text:  func() string { return SystemText(info()) },
	}
}

// SystemText renders the system section.
func SystemText(i SystemInfo) string {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	var b strings.Builder
	fmt.Fprintf(&b, "Hostname:    %s\n", i.Hostname)
	fmt.Fprintf(&b, "Board:       %s\n", i.Model)
	if i.Host != "" {
		fmt.Fprintf(&b, "Host power:  %s\n", i.Host)
	}
	if i.Panel != "" {
		fmt.Fprintf(&b, "Front panel: %s\n", i.Panel)
	}
	fmt.Fprintf(&b, "Firmware:    cairn %s\n", buildinfo.Version())
	if i.Boot != "" {
		fmt.Fprintf(&b, "Boot:        %s\n", i.Boot)
	}
	fmt.Fprintf(&b, "Uptime:      %s\n", time.Since(i.Start).Round(time.Second))
	if i.CPUIdle != nil {
		fmt.Fprintf(&b, "CPU idle:    %s of %s\n", i.CPUIdle().Round(time.Millisecond), time.Since(i.Start).Round(time.Millisecond))
	}
	fmt.Fprintf(&b, "Heap:        %d KiB in use, %d KiB from the system\n", ms.HeapInuse>>10, ms.Sys>>10)
	fmt.Fprintf(&b, "Runtime:     %s/%s %s\n", runtime.GOOS, runtime.GOARCH, runtime.Version())
	return b.String()
}

// Tree returns the section that shows the supervision tree.
func Tree(tree func() supervise.Tree) Section {
	return Section{
		Name: "tree",
		Help: "supervision tree",
		Text: func() string { return TreeText(tree()) },
	}
}

// TreeText lists the supervised children with their state and starts.
func TreeText(t supervise.Tree) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s)", t.Name, t.Strategy)
	for _, c := range t.Children {
		fmt.Fprintf(&b, "\n  %-10s %-9s %-9s starts %d", c.Name, c.State, c.Restart, c.Starts)
	}
	return b.String()
}

// Sensors returns the section that shows the measurements of the board.
func Sensors(sensors func() []busview.Sensor) Section {
	return Section{
		Name: "sensors",
		Help: "voltages, fans and temperatures",
		Text: func() string { return SensorsText(sensors()) },
	}
}

// SensorsText lists the readings, with the reason for those that failed.
func SensorsText(sensors []busview.Sensor) string {
	if len(sensors) == 0 {
		return "nothing is known about the sensors"
	}
	lines := make([]string, len(sensors))
	for i, s := range sensors {
		value, verdict := "-", "unavailable"
		if r := s.Reading; !r.GetUnavailable() {
			digits := 0
			if r.GetType() == v1.SensorType_SENSOR_TYPE_VOLTAGE {
				digits = 3
			}
			value, verdict = fmt.Sprintf("%.*f %s", digits, r.GetValue(), r.GetUnit()), judged(r.GetHealth())
		}
		lines[i] = fmt.Sprintf("%-12s %10s  %s", s.Info.GetName(), value, verdict)
		if why := s.Reading.GetReason(); why != "" {
			lines[i] += " (" + why + ")"
		}
	}
	return strings.Join(lines, "\n")
}

// Fans returns the section that shows what drives the fans.
func Fans(fans func() []*v1.FanReading) Section {
	return Section{
		Name: "fans",
		Help: "what the fan control does and why",
		Text: func() string { return FansText(fans()) },
	}
}

// FansText lists the fans with their duty, or why they run at full speed.
func FansText(fans []*v1.FanReading) string {
	if len(fans) == 0 {
		return "nothing is known about the fans"
	}
	lines := make([]string, len(fans))
	for i, f := range fans {
		speed := "-"
		if f.Rpm != nil {
			speed = fmt.Sprintf("%d rpm", f.GetRpm())
		}
		does := fmt.Sprintf("driven at %d %%", f.GetDutyPercent())
		if f.GetReleased() {
			does = "full speed (" + f.GetReason() + ")"
		}
		lines[i] = fmt.Sprintf("%-12s %10s  %s", f.GetFanId(), speed, does)
		if f.CurvePercent != nil {
			lines[i] += fmt.Sprintf(", the curve asks for %d %%", f.GetCurvePercent())
		}
	}
	return strings.Join(lines, "\n")
}

func judged(h v1.Health) string {
	switch h {
	case v1.Health_HEALTH_OK:
		return "ok"
	case v1.Health_HEALTH_WARNING:
		return "warning"
	case v1.Health_HEALTH_CRITICAL:
		return "critical"
	}
	return "not judged"
}

// State returns the section that shows the state of the BMC, which is nil if it
// is not known.
func State(state func() *v1.BmcState) Section {
	return Section{
		Name: "state",
		Help: "state of the BMC and what is wrong",
		Text: func() string { return StateText(state()) },
	}
}

// StateText renders the state of the BMC with its problems.
func StateText(s *v1.BmcState) string {
	if s == nil {
		return "BMC:         unknown, the internal bus does not answer"
	}
	phase := strings.ToLower(strings.TrimPrefix(s.GetPhase().String(), "BMC_PHASE_"))
	var out strings.Builder
	fmt.Fprintf(&out, "BMC:         %s for %s", phase, time.Since(s.GetSince().AsTime()).Round(time.Second))
	for _, p := range s.GetProblems() {
		fmt.Fprintf(&out, "\n  %-10s %s: %s", p.GetPart(), judged(p.GetSeverity()), p.GetText())
	}
	return out.String()
}
