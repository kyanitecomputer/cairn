// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"testing"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/config"
)

// outage is a platform whose power was lost.
type outage struct{ *platform }

func (outage) PowerLost() bool { return true }

// TestPowerLoss goes from the setting over the bus to the button.
func TestPowerLoss(t *testing.T) {
	kv := ramStore(t)
	settings := config.New(kv, config.Defaults{Host: true})
	if err := (restoreSettings{settings}).SetRestore(config.RestoreLast, 0); err != nil {
		t.Fatal(err)
	}
	if err := settings.KeepOn(true); err != nil {
		t.Fatal(err)
	}
	p := outage{newPlatform()}
	h := &buttons{}
	cfg := board(p)
	cfg.Host.Lines, cfg.Host.settle, cfg.Store = h, 50*time.Millisecond, store{kv: kv}
	b := start(t, cfg)
	p.typeUntil(t, "power status", "(power on by the restore policy)")
	if _, n := h.state(); n != 1 || b.host.Power() != bmcdev.PowerOn {
		t.Errorf("the button was pressed %d times, the host is %s", n, b.host.Power())
	}
}
