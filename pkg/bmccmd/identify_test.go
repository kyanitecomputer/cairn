// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package bmccmd_test

import (
	"errors"
	"strings"
	"testing"

	"src.kyanite.computer/cairn/pkg/bmccmd"
	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
)

func TestIdentify(t *testing.T) {
	leds := &redfishtest.States{}
	c := bmccmd.Identify(leds, "alice", "ssh")
	expect := func(args, want string) {
		t.Helper()
		if out, err := c.Run(strings.Fields(args)); err != nil || !strings.HasPrefix(out, want) {
			t.Errorf("identify %s: %q, %v", args, out, err)
		}
	}
	expect("", "location LED: unknown")
	leds.AddLocation()
	expect("", "location LED: off")
	expect("on", "location LED: on")
	expect("", "location LED: on")
	expect("off", "location LED: off")
	expect("blink", "usage: ")
	leds.Refuse(errors.New("broken"))
	if out, err := c.Run([]string{"on"}); err == nil {
		t.Errorf("a broken LED: %q", out)
	}
}
