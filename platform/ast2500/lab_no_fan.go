// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && !lab

package ast2500

import (
	"src.kyanite.computer/cairn/pkg/control"
	"src.kyanite.computer/cairn/platform/ast2500/measure"
)

// fanLab is empty in a production image.
type fanLab struct{}

func (*fanLab) wrap(d *measure.Driver, _ []control.Fan) control.Driver { return d }
