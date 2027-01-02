// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && lab

package main

import "src.kyanite.computer/cairn/platform/ast2500/measure"

// driveFans lets the lab command fan drive the fan. Nothing else does.
var driveFans = measure.PWM
