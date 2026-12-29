// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package bmccmd

import (
	"context"
	"fmt"
	"strings"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/core/console"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

// Host is the host as a client of the internal bus has it, such as a
// [busview.View].
type Host interface {
	// Host returns nil if the state is not known.
	Host() *v1.HostState
	// RequestPower returns once the request was accepted or refused.
	RequestPower(ctx context.Context, r bmcdev.PowerRequest) error
}

const (
	// firstLook is when an accepted action has shown in the state.
	firstLook = 300 * time.Millisecond
	// lastLook is longer than switching the host on or cutting its power may
	// take.
	lastLook = 10 * time.Second
)

// powerWords are the arguments of the power command that do something, in the
// order of its help. wait says that the result is there soon.
var powerWords = []struct {
	word   string
	action bmcdev.PowerAction
	wait   bool
}{
	{"on", bmcdev.ActionOn, true},
	{"off", bmcdev.ActionGracefulOff, false},
	{"force-off", bmcdev.ActionForceOff, true},
	{"reset", bmcdev.ActionReset, false},
	{"cycle", bmcdev.ActionCycle, false},
	{"nmi", bmcdev.ActionNMI, false},
}

// Power returns the power command, which shows and switches the host. actor and
// source say in the log who did it and from where.
func Power(host Host, actor, source string) console.Command {
	words := []string{"status"}
	for _, w := range powerWords {
		words = append(words, w.word)
	}
	usage := "usage: power " + strings.Join(words, "|") + "\noff asks the operating system to shut down, force-off cuts the power"
	return console.Command{
		Name: "power",
		Help: "power " + strings.Join(words, "|") + " — power of the host",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return words
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			if len(args) != 1 {
				return usage, nil
			}
			if args[0] == "status" {
				return "host power: " + HostText(host.Host()), nil
			}
			for _, w := range powerWords {
				if w.word != args[0] {
					continue
				}
				if err := host.RequestPower(context.Background(), bmcdev.PowerRequest{Action: w.action, Actor: actor, Source: source}); err != nil {
					return "", fmt.Errorf("%s: %w", w.action, err)
				}
				if !w.wait {
					return w.action.String() + " accepted, power status and the log tell how it goes", nil
				}
				return "host power: " + HostText(settled(host)), nil
			}
			return usage, nil
		},
	}
}

// settled waits until the host is no longer on the way to another state.
func settled(host Host) *v1.HostState {
	time.Sleep(firstLook)
	for end := time.Now().Add(lastLook); ; time.Sleep(firstLook) {
		s := host.Host()
		switch s.GetPowerState() {
		case v1.PowerState_POWER_STATE_POWERING_ON, v1.PowerState_POWER_STATE_POWERING_OFF:
			if time.Now().Before(end) {
				continue
			}
		}
		return s
	}
}

// HostText renders the power of the host, and why it is so.
func HostText(s *v1.HostState) string {
	if s == nil {
		return "unknown, the internal bus does not answer"
	}
	power := "unknown"
	if p := s.GetPowerState(); p != v1.PowerState_POWER_STATE_UNSPECIFIED {
		power = strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(p.String(), "POWER_STATE_"), "_", " "))
	}
	if s.GetFault() {
		power += ", the last action failed"
	}
	return fmt.Sprintf("%s for %s (%s)", power, time.Since(s.GetSince().AsTime()).Round(time.Second), s.GetCause())
}

// PanelText renders who handles the buttons of the front panel.
func PanelText(s *v1.HostState) string {
	switch s.GetPanelButtons() {
	case v1.PanelButtons_PANEL_BUTTONS_DIRECT:
		return "connected to the host"
	case v1.PanelButtons_PANEL_BUTTONS_MANAGED:
		return "handled by the BMC"
	case v1.PanelButtons_PANEL_BUTTONS_LOCKED:
		return "disabled"
	}
	return ""
}
