// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && mgmt_shared && !mgmt_failover

package main

// defaultMgmtInterface is the port that carries the management address until
// the configuration says otherwise, see mgmtiface_default.go.
const defaultMgmtInterface = "shared"
