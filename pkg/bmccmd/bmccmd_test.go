// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package bmccmd_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"src.kyanite.computer/cairn/pkg/bmccmd"
	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/busview"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/supervise"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

func sections() []bmccmd.Section {
	return []bmccmd.Section{
		{Name: "system", Alias: "sys", Help: "the system", Text: func() string { return "system text" }},
		{Name: "net", Help: "the ports", Text: func() string { return "net text" }},
	}
}

func TestShow(t *testing.T) {
	cmd := bmccmd.Show(sections()...)
	if want := "show system|net — the system, the ports"; cmd.Help != want {
		t.Errorf("Help = %q, want %q", cmd.Help, want)
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"name", []string{"system"}, "system text"},
		{"alias", []string{"sys"}, "system text"},
		{"second", []string{"net"}, "net text"},
		{"none", nil, "usage: show system|net"},
		{"unknown", []string{"sku"}, "usage: show system|net"},
		{"alias of nothing", []string{"n"}, "usage: show system|net"},
		{"too many", []string{"net", "x"}, "usage: show system|net"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := cmd.Run(tc.args)
			if err != nil || got != tc.want {
				t.Errorf("Run(%v) = %q, %v, want %q", tc.args, got, err, tc.want)
			}
		})
	}
	if got := cmd.Complete(nil, ""); len(got) != 2 || got[0] != "system" || got[1] != "net" {
		t.Errorf("Complete = %v", got)
	}
	if got := cmd.Complete([]string{"net"}, ""); got != nil {
		t.Errorf("Complete after a section = %v", got)
	}
}

func TestPower(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
		sets []bool
		is   bmcdev.PowerState
	}{
		{"status of a new chassis", []string{"status"}, "chassis power: unknown", nil, bmcdev.PowerUnknown},
		{"on", []string{"on"}, "chassis power on requested", []bool{true}, bmcdev.PowerOn},
		{"off", []string{"off"}, "chassis power off requested", []bool{false}, bmcdev.PowerOff},
		{"no argument", nil, "usage: power on|off|status", nil, bmcdev.PowerUnknown},
		{"unknown", []string{"cycle"}, "usage: power on|off|status", nil, bmcdev.PowerUnknown},
		{"too many", []string{"on", "off"}, "usage: power on|off|status", nil, bmcdev.PowerUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chassis := &redfishtest.Chassis{}
			got, err := bmccmd.Power(chassis).Run(tc.args)
			if err != nil || got != tc.want {
				t.Errorf("Run(%v) = %q, %v, want %q", tc.args, got, err, tc.want)
			}
			if len(chassis.Sets) != len(tc.sets) || len(tc.sets) == 1 && chassis.Sets[0] != tc.sets[0] {
				t.Errorf("SetPower calls = %v, want %v", chassis.Sets, tc.sets)
			}
			if chassis.Power() != tc.is {
				t.Errorf("power = %s, want %s", chassis.Power(), tc.is)
			}
		})
	}
}

type failing struct{ redfishtest.Chassis }

func (*failing) SetPower(bool) error { return errors.New("no power good") }

func TestPowerFails(t *testing.T) {
	for _, arg := range []string{"on", "off"} {
		if _, err := bmccmd.Power(&failing{}).Run([]string{arg}); err == nil {
			t.Errorf("power %s: no error", arg)
		}
	}
}

func TestSystemText(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cpuIdle func() time.Duration
		want    []string
		not     []string
	}{
		{"with idle time", func() time.Duration { return time.Second }, []string{"CPU idle:    1s of"}, nil},
		{"without idle time", nil, nil, []string{"CPU idle"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := bmccmd.SystemText(bmccmd.SystemInfo{
				Hostname: "bmc-1",
				Chassis:  &redfishtest.Chassis{},
				Boot:     "#3, reset by power-on",
				Start:    time.Now(),
				CPUIdle:  tc.cpuIdle,
			})
			want := append([]string{
				"Hostname:    bmc-1\n",
				"Chassis:     Gigabyte MJ11-EC1 (power unknown)\n",
				"Boot:        #3, reset by power-on\n",
				"Uptime:      ",
				"Heap:        ",
				"Runtime:     ",
			}, tc.want...)
			for _, w := range want {
				if !strings.Contains(out, w) {
					t.Errorf("output lacks %q:\n%s", w, out)
				}
			}
			for _, w := range tc.not {
				if strings.Contains(out, w) {
					t.Errorf("output has %q:\n%s", w, out)
				}
			}
		})
	}
}

func TestTreeText(t *testing.T) {
	tree := supervise.Tree{
		Name:     "cairn",
		Strategy: supervise.OneForOne,
		Children: []supervise.ChildInfo{
			{Name: "console", State: supervise.StateRunning, Restart: supervise.Permanent, Starts: 2},
		},
	}
	got := bmccmd.TreeText(tree)
	for _, w := range []string{"cairn (", "\n  console ", "starts 2"} {
		if !strings.Contains(got, w) {
			t.Errorf("output lacks %q:\n%s", w, got)
		}
	}
}

func newConfig(t *testing.T) bmccmd.Config {
	t.Helper()
	store, err := cfgstore.OpenRAM(2 << 20)
	if err != nil {
		t.Fatal(err)
	}
	c := bmccmd.DefaultConfig()
	c.Cfg = config.New(store, config.Defaults{Hostname: "bmc-1"})
	c.Chassis = &redfishtest.Chassis{}
	c.Sections = sections()
	return c
}

func TestSensorsText(t *testing.T) {
	const volts, fan = v1.SensorType_SENSOR_TYPE_VOLTAGE, v1.SensorType_SENSOR_TYPE_FAN_SPEED
	got := bmccmd.Sensors(func() []busview.Sensor {
		return []busview.Sensor{
			{Info: &v1.SensorInfo{Name: "P_12V"}, Reading: &v1.SensorReading{Type: volts, Unit: "V", Value: 12.0088, Health: v1.Health_HEALTH_OK}},
			{Info: &v1.SensorInfo{Name: "P_5V"}, Reading: &v1.SensorReading{Type: volts, Unit: "V", Value: 0.02}},
			{Info: &v1.SensorInfo{Name: "CPU_FAN"}, Reading: &v1.SensorReading{Type: fan, Unit: "rpm", Health: v1.Health_HEALTH_CRITICAL}},
			{Info: &v1.SensorInfo{Name: "CPU_FAN"}, Reading: &v1.SensorReading{Type: fan, Unit: "rpm", Unavailable: true, Reason: "no answer"}},
		}
	}).Text()
	want := "P_12V          12.009 V  ok\n" +
		"P_5V            0.020 V  not judged\n" +
		"CPU_FAN           0 rpm  critical\n" +
		"CPU_FAN               -  unavailable (no answer)"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestStateText(t *testing.T) {
	got := bmccmd.StateText(&v1.BmcState{
		Phase: v1.BmcPhase_BMC_PHASE_DEGRADED, Since: timestamppb.Now(),
		Problems: []*v1.BmcProblem{{Part: "store", Text: "broken", Severity: v1.Health_HEALTH_CRITICAL}},
	})
	if want := "BMC:         degraded for 0s\n  store      critical: broken"; got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := bmccmd.StateText(nil); !strings.Contains(got, "unknown") {
		t.Errorf("without a bus: %s", got)
	}
}

func TestNewShell(t *testing.T) {
	full := newConfig(t)
	for _, tc := range []struct {
		name string
		edit func(*bmccmd.Config)
		ok   bool
	}{
		{"complete", func(*bmccmd.Config) {}, true},
		{"no configuration", func(c *bmccmd.Config) { c.Cfg = nil }, false},
		{"no chassis", func(c *bmccmd.Config) { c.Chassis = nil }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := full
			tc.edit(&c)
			sh, err := bmccmd.NewShell(c)
			if (err == nil) != tc.ok || (sh != nil) != tc.ok {
				t.Fatalf("NewShell = %v, %v", sh, err)
			}
			if !tc.ok && !errors.Is(err, bmccmd.ErrNoConfig) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

// pipe feeds a shell the lines of a session and keeps what it wrote.
type pipe struct {
	in  *strings.Reader
	out bytes.Buffer
}

func (p *pipe) Read(b []byte) (int, error)  { return p.in.Read(b) }
func (p *pipe) Write(b []byte) (int, error) { return p.out.Write(b) }

func TestSession(t *testing.T) {
	c := newConfig(t)
	c.Commands = []console.Command{{Name: "extra", Run: func([]string) (string, error) { return "from the target", nil }}}
	resets := 0
	c.Reset = func() { resets++ }
	sh, err := bmccmd.NewShell(c)
	if err != nil {
		t.Fatal(err)
	}
	p := &pipe{in: strings.NewReader("show sys\rpower on\rconfig get hostname\rextra\rreboot\r")}
	sh.Run(p)
	out := p.out.String()
	for _, w := range []string{"Cairn BMC console", "cairn# ", "system text", "chassis power on requested", "bmc-1", "from the target"} {
		if !strings.Contains(out, w) {
			t.Errorf("session lacks %q:\n%s", w, out)
		}
	}
	if resets != 1 {
		t.Errorf("reboot called Reset %d times", resets)
	}
}
