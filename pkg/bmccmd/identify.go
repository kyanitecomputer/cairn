// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package bmccmd

import (
	"context"

	"src.kyanite.computer/core/console"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

// Indicators is the location LED as a client of the internal bus has it, such as
// a [busview.View].
type Indicators interface {
	// Indicators returns nil if the state is not known.
	Indicators() *v1.IndicatorState
	// SetLocation returns once the LED is switched.
	SetLocation(ctx context.Context, on bool, account, source string) error
}

// Identify returns the identify command, which switches the LED that finds the
// machine in the rack. actor and source say in the log who did it and from where.
func Identify(leds Indicators, actor, source string) console.Command {
	words := []string{"on", "off"}
	return console.Command{
		Name: "identify",
		Help: "identify [on|off] — light the location LED, to find this machine",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return words
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			switch {
			case len(args) == 0:
				switch s := leds.Indicators(); {
				case s == nil:
					return "location LED: unknown, the internal bus does not answer", nil
				case s.GetLocationActive():
					return "location LED: on", nil
				}
				return "location LED: off", nil
			case len(args) == 1 && (args[0] == "on" || args[0] == "off"):
				if err := leds.SetLocation(context.Background(), args[0] == "on", actor, source); err != nil {
					return "", err
				}
				return "location LED: " + args[0], nil
			}
			return "usage: identify [on|off]", nil
		},
	}
}
