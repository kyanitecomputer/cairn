// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package blobkv

import (
	"errors"
	"fmt"

	"src.kyanite.computer/core/pqtls"
)

// Certs keeps the device certificates of core/pqtls in a [Store], whose
// values may be larger than a record of the key-value store.
type Certs struct {
	Store *Store
}

var _ pqtls.Store = Certs{}

// Get returns the value of key, or nil when there is none. A value that
// fails its check wraps [pqtls.ErrCorrupt], which pqtls replaces.
func (c Certs) Get(key string) ([]byte, error) {
	b, err := c.Store.Load(key)
	if errors.Is(err, ErrCorrupt) {
		err = fmt.Errorf("%w: %w", pqtls.ErrCorrupt, err)
	}
	return b, err
}

// Set stores val under key; an empty val clears it.
func (c Certs) Set(key string, val []byte) error {
	if len(val) == 0 {
		return c.Store.Delete(key)
	}
	return c.Store.Save(key, val)
}
