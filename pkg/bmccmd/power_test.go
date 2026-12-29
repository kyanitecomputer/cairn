// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package bmccmd_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/bmccmd"
	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

func TestPower(t *testing.T) {
	for word, want := range map[string]struct {
		out    string
		action bmcdev.PowerAction
	}{
		"status":    {"host power: unknown, the internal bus", 0},
		"on":        {"host power: on for 0s (power on)", bmcdev.ActionOn},
		"off":       {"graceful shutdown accepted", bmcdev.ActionGracefulOff},
		"force-off": {"host power: off for 0s (force off)", bmcdev.ActionForceOff},
		"reset":     {"reset accepted", bmcdev.ActionReset},
		"cycle":     {"power cycle accepted", bmcdev.ActionCycle},
		"nmi":       {"NMI accepted", bmcdev.ActionNMI},
		"":          {"usage: power status|on|off|force-off|", 0},
		"dance":     {"usage: ", 0},
		"on off":    {"usage: ", 0},
	} {
		synctest.Test(t, func(t *testing.T) {
			host := &redfishtest.States{}
			out, err := bmccmd.Power(host, "alice", "ssh").Run(strings.Fields(word))
			if err != nil || !strings.HasPrefix(out, want.out) {
				t.Errorf("power %s: %q, %v", word, out, err)
			}
			asked := host.Asked()
			if want.action == 0 && len(asked) == 0 {
				return
			}
			if len(asked) != 1 || asked[0] != (bmcdev.PowerRequest{Action: want.action, Actor: "alice", Source: "ssh"}) {
				t.Errorf("power %s asked for %v", word, asked)
			}
		})
	}
}

func TestPowerRefused(t *testing.T) {
	host := &redfishtest.States{}
	host.Refuse(bmcdev.ErrPowerBusy)
	if out, err := bmccmd.Power(host, "alice", "ssh").Run([]string{"reset"}); !errors.Is(err, bmcdev.ErrPowerBusy) {
		t.Errorf("a refused reset: %q, %v", out, err)
	}
}

// slow is a host that takes its time to come on.
type slow struct{ *redfishtest.States }

func (s slow) RequestPower(context.Context, bmcdev.PowerRequest) error {
	s.SetHost(v1.PowerState_POWER_STATE_POWERING_ON)
	time.AfterFunc(3*time.Second, func() { s.SetHost(v1.PowerState_POWER_STATE_ON) })
	return nil
}

// TestPowerWaits: on tells the result, and not that the host is on its way.
func TestPowerWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out, err := bmccmd.Power(slow{&redfishtest.States{}}, "alice", "ssh").Run([]string{"on"})
		if err != nil || !strings.HasPrefix(out, "host power: on for") {
			t.Errorf("%q, %v", out, err)
		}
	})
}
