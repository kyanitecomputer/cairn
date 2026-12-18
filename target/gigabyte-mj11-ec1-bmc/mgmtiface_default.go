// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && !mgmt_shared && !mgmt_failover

package main

// defaultMgmtInterface is the port that carries the management address until
// the configuration says otherwise. The mgmt_shared and mgmt_failover build
// tags change it, for images that are tested on a cable in the shared port.
const defaultMgmtInterface = "dedicated"
