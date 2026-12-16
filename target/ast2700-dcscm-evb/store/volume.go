// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package store

import (
	"errors"
	"fmt"
	"log/slog"

	"src.kyanite.computer/scree"
	"src.kyanite.computer/scree/blkdev"
)

// Volume names a Scree volume on the FMC SPI NOR.
type Volume string

// The volumes of the board.
const (
	// JetStream is the backing store of the NATS streams.
	JetStream Volume = "jetstream"

	// Config is the config and TLS volume.
	Config Volume = "config"
)

// format formats dev, giving all but the four super and master blocks to the
// journal.
func format(dev blkdev.BlockDevice) error {
	return scree.Format(dev, scree.FormatOptions{JournalBlocks: dev.BlockCount() - 4})
}

// mountOrFormatBlank checks that dev holds a Scree volume, which it formats if
// the flash is blank. Any other mount failure leaves the device as it is.
func mountOrFormatBlank(v Volume, dev blkdev.BlockDevice) error {
	st, err := scree.Mount(dev, scree.MountOptions{})
	switch {
	case err == nil:
		_ = st.Close()
		slog.Info("store: mounted existing Scree volume", "volume", v)
		return nil
	case errors.Is(err, scree.ErrNotFormatted):
		slog.Info("store: blank flash, formatting a fresh volume", "volume", v)
		return format(dev)
	}
	return fmt.Errorf("store: volume %s does not mount and is left as it is: %w (storefmt %s erases and formats it)", v, err, v)
}
