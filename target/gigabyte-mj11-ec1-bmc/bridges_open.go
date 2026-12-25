// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && openbridges

package main

// openBridges leaves the host its ways into the BMC. This is a development
// build: its host can read and write everything on the BMC.
const openBridges = true
