// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package flashstore is what the boards share of keeping a Scree volume on a
// region of their flash: the policy for when a volume may be formatted, and
// for flash that does not answer.
package flashstore

import (
	"errors"
	"fmt"
	"log/slog"

	"src.kyanite.computer/scree"
	"src.kyanite.computer/scree/blkdev"
)

// ErrNoChip reports flash that reads as blank because no chip answers.
var ErrNoChip = errors.New("no flash chip answers")

// Chip is the flash chip that a volume is on.
type Chip interface {
	// ReadID returns the JEDEC ID of the chip.
	ReadID() [3]byte
}

// readTries is how often a read is tried.
const readTries = 3

type retryReads struct{ blkdev.BlockDevice }

// RetryReads returns dev with failed reads tried again, so that a passing bus
// error at boot does not leave the board without its volume. It does not pause
// in between, as a board may mount before it can sleep.
func RetryReads(dev blkdev.BlockDevice) blkdev.BlockDevice { return retryReads{dev} }

func (d retryReads) ReadAt(block, off int, dst []byte) error {
	var err error
	for range readTries {
		if err = d.BlockDevice.ReadAt(block, off, dst); err == nil {
			return nil
		}
		slog.Warn("store: flash read failed", "block", block, "offset", off, "err", err)
	}
	return err
}

// Format formats dev, giving all but the four super and master blocks to the
// journal. It destroys what the device holds.
func Format(dev blkdev.BlockDevice) error {
	return scree.Format(dev, scree.FormatOptions{JournalBlocks: dev.BlockCount() - 4})
}

// MountOrFormatBlank checks that dev, on chip, holds a Scree volume, which it
// formats if the flash is blank. Any other mount failure leaves the device as
// it is: its content may be recoverable, and fix names what the operator can
// run to erase and format it. name only identifies the volume in logs and
// errors. It reports whether it formatted the device.
func MountOrFormatBlank(name string, dev blkdev.BlockDevice, chip Chip, fix string) (formatted bool, err error) {
	st, err := scree.Mount(dev, scree.MountOptions{})
	if errors.Is(err, scree.ErrNotFormatted) {
		// A bus without an answer reads as blank flash. Mount again, as it may
		// have come back only for the ID.
		if id := chip.ReadID(); id == [3]byte{} || id == [3]byte{0xff, 0xff, 0xff} {
			return false, fmt.Errorf("store: volume %s is left as it is: %w", name, ErrNoChip)
		}
		st, err = scree.Mount(dev, scree.MountOptions{})
	}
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
