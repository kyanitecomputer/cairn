// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package store

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"

	"src.kyanite.computer/core/cfgstore"
)

// The records of the stress test: more than one key, so that a compaction has
// something to keep, and values of about a device certificate chunk.
const (
	stressKeys = 8
	stressSize = 1024
)

// KV is what the stress test needs of the configuration store.
type KV interface {
	Get(key string) ([]byte, error)
	Set(key string, val []byte) error
	Delete(key string) error
}

func stressKey(n uint64) string { return fmt.Sprintf("lab.stress%d", n%stressKeys) }

// Stress writes numbered records until ctx ends, and calls acked with the
// number of each one that the store took. A reset or a power cut may lose the
// write that was running, and none before it: StressCheck tells after the boot.
func Stress(ctx context.Context, kv KV, acked func(uint64)) error {
	n, err := StressCheck(kv)
	if err != nil {
		return err
	}
	val := make([]byte, stressSize)
	for ctx.Err() == nil {
		n++
		for i := range val {
			val[i] = byte(n) + byte(i)
		}
		binary.LittleEndian.PutUint64(val, n)
		binary.LittleEndian.PutUint32(val[stressSize-4:], crc32.ChecksumIEEE(val[:stressSize-4]))
		if err := kv.Set(stressKey(n), val); err != nil {
			return fmt.Errorf("write %d: %w", n, err)
		}
		acked(n)
	}
	return nil
}

// StressCheck returns the number of the last record that is stored, 0 if there
// is none. It fails if one of those before it is missing or not what was
// written. It cannot know of records lost at the end: compare the number with
// the last one that Stress acknowledged.
func StressCheck(kv KV) (uint64, error) {
	var last uint64
	nums := make(map[uint64]bool)
	for k := range uint64(stressKeys) {
		val, err := kv.Get(stressKey(k))
		if errors.Is(err, cfgstore.ErrNotFound) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if len(val) != stressSize || crc32.ChecksumIEEE(val[:stressSize-4]) != binary.LittleEndian.Uint32(val[stressSize-4:]) {
			return 0, fmt.Errorf("%s is not what was written", stressKey(k))
		}
		n := binary.LittleEndian.Uint64(val)
		nums[n] = true
		last = max(last, n)
	}
	for n := last; n > 0 && n+stressKeys > last; n-- {
		if !nums[n] {
			return 0, fmt.Errorf("record %d is lost, the last one is %d", n, last)
		}
	}
	return last, nil
}

// StressClean deletes the records of the stress test.
func StressClean(kv KV) error {
	for k := range uint64(stressKeys) {
		if err := kv.Delete(stressKey(k)); err != nil && !errors.Is(err, cfgstore.ErrNotFound) {
			return err
		}
	}
	return nil
}
