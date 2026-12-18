// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package store

// Volume names a Scree volume on the FMC SPI NOR.
type Volume string

// The volumes of the board.
const (
	// JetStream is the backing store of the NATS streams.
	JetStream Volume = "jetstream"

	// Config is the config and TLS volume.
	Config Volume = "config"
)
