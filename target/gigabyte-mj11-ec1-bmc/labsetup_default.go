// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && !lab

package main

import "src.kyanite.computer/core/operator"

// labSetup has nothing to set up: a production image has no lab services.
func labSetup(func() *operator.Operator) ([]operator.Service, any) { return nil, nil }
