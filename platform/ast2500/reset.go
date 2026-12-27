// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2500

import (
	soc "github.com/usbarmory/tamago/soc/aspeed/ast2500"

	"src.kyanite.computer/cairn/platform/internal/crash"
	"src.kyanite.computer/core/crashrec"
)

// takeReset decodes why the BMC started from the reset flags of the SCU and
// of WDT1, then clears them. Call it once per boot, before anything else reads the
// flags. After power-on fstart's own reset through WDT3 (SCU3C bit 4) shows up
// next to the power-on flag.
func takeReset() crashrec.Reset {
	status := soc.ReadResetStatus()
	if soc.WDT1.TimedOut() {
		status |= soc.ResetWDT1
	}
	soc.ClearResetStatus()
	soc.WDT1.ClearTimeout()

	return crash.Cause(status, soc.ResetPowerOn, soc.ResetExternal,
		soc.ResetWDT1|soc.ResetWDT2|soc.ResetWDT3, uint32(status))
}
