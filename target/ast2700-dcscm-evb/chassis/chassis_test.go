// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package chassis

import (
	"errors"
	"testing"

	"src.kyanite.computer/cairn/pkg/bmcdev"
)

func TestSetPowerIsRefusedAndPowerStaysUnknown(t *testing.T) {
	d := New("test")
	for _, on := range []bool{true, false} {
		err := d.SetPower(on)
		if !errors.Is(err, bmcdev.ErrPowerUnsupported) || !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("SetPower(%v) = %v, want ErrPowerUnsupported", on, err)
		}
		if got := d.Power(); got != bmcdev.PowerUnknown {
			t.Errorf("Power after SetPower(%v) = %s, want unknown", on, got)
		}
	}
}
