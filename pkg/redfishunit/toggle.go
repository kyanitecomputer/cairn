// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishunit

import (
	"fmt"

	"src.kyanite.computer/core/console"
)

// toggle is a surface that the console turns on and off: the opt-out for a BMC
// that is not to be managed this way.
type toggle struct {
	name, label, help string
	enabled           func() bool
	set               func(bool) error
	atBoot            func(kept bool) bool
}

// command returns the console command of t for the services of u. It takes
// effect at once, also when the setting cannot be stored. kept says whether the
// configuration survives a restart.
func (t toggle) command(u *Unit, kept bool, status func() string) console.Command {
	usage := "usage: " + t.name + " [on|off]"
	return console.Command{
		Name: t.name,
		Help: t.name + " [on|off] — show or set whether " + t.help,
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"on", "off"}
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			if len(args) > 1 {
				return usage, nil
			}
			if len(args) == 0 {
				return t.label + ": " + onOff(t.enabled()) + "\nNetwork management: " + status(), nil
			}
			on := args[0] == "on"
			if !on && args[0] != "off" {
				return usage, nil
			}
			was := t.enabled()
			err := t.set(on)
			if was && !on && u.Service != nil {
				u.Service.Reset()
			}
			u.notify()
			out := t.label + ": " + onOff(on)
			if err != nil {
				out += fmt.Sprintf("\nThe setting could not be stored: %v", err)
			}
			if next := t.atBoot(kept); next != on {
				out += "\nIt is not kept: " + t.label + " is " + onOff(next) + " again after a restart"
			}
			return out, nil
		},
	}
}
