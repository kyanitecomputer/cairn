// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && lab

package main

import (
	"context"
	"time"

	sercon "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/console"
	"src.kyanite.computer/core/operator"
)

// labSetup returns the services of the lab build and what its console
// commands operate on: the service the faults are injected in, and the
// supervisor loop they may stall. op is read when a fault runs, as the
// operator exists only after the services.
func labSetup(op func() *operator.Operator) ([]operator.Service, any) {
	faults := sercon.NewFaults()
	return []operator.Service{operator.Permanent(faults)}, &sercon.LabOptions{
		Faults: faults,
		Stall:  func(d time.Duration) error { return op().Stall(context.Background(), d) },
	}
}
