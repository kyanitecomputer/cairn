// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && !lab

package main

import (
	"src.kyanite.computer/aspeed-go/hal/pwmtach"
	"src.kyanite.computer/cairn/platform/ast2500/measure"
)

// driveFans is nil until driving the fan was tried on the board: the image only
// shows what the curve asks for, and has no code that takes the pin.
var driveFans func(*pwmtach.Controller) measure.Outputs
