// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package flashstore is what the boards share of keeping a Scree volume on a
// region of their flash: the policy for when a volume may be formatted.
package flashstore

import (
	"errors"
	"fmt"
	"log/slog"

	"src.kyanite.computer/scree"
	"src.kyanite.computer/scree/blkdev"
)

// Format formats dev, giving all but the four super and master blocks to the
// journal. It destroys what the device holds.
func Format(dev blkdev.BlockDevice) error {
	return scree.Format(dev, scree.FormatOptions{JournalBlocks: dev.BlockCount() - 4})
}

// MountOrFormatBlank checks that dev holds a Scree volume, which it formats if
// the flash is blank. Any other mount failure leaves the device as it is: its
// content may be recoverable, and fix names what the operator can run to erase
// and format it. name only identifies the volume in logs and errors. It
// reports whether it formatted the device.
func MountOrFormatBlank(name string, dev blkdev.BlockDevice, fix string) (formatted bool, err error) {
	st, err := scree.Mount(dev, scree.MountOptions{})
	switch {
	case err == nil:
		_ = st.Close()
		slog.Info("store: mounted existing Scree volume", "volume", name)
		return false, nil
	case errors.Is(err, scree.ErrNotFormatted):
		slog.Info("store: blank flash, formatting a fresh volume", "volume", name)
		return true, Format(dev)
	}
	return false, fmt.Errorf("store: volume %s does not mount and is left as it is: %w (%s erases and formats it)", name, err, fix)
}
