// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build !lab

package cairn

import (
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/operator"
)

// A production image has nothing of the lab build.
func (*BMC) labServices() []operator.Service { return nil }
func (*BMC) labCommands() []console.Command  { return nil }
