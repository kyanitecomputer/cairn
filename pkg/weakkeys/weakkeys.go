// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package weakkeys removes the keys that a device made with a predictable
// random number generator.
//
// Until the end of 2026 the AST2700 took all random data from a counter with a
// constant seed. Anyone can compute the SSH and TLS keys that such an image
// made, so they have to go before a server uses them again.
package weakkeys

import (
	"errors"
	"fmt"

	"src.kyanite.computer/core/cfgstore"
)

// marker says that the keys in the store come from the hardware generator.
const marker = "keys.hwrng"

// made lists the keys that images with the predictable generator stored, with
// the certificates that belong to them. Later images keep their TLS keys
// elsewhere.
var made = []string{
	"ssh.host_key_ed25519", "ssh.host_key_ecdsa_p384", "ssh.host_key_mldsa44_ed25519", "ssh.host_key_mldsa65",
	"web.tls_cert", "web.tls_key", "web.tls_cert_mldsa", "web.tls_key_mldsa",
}

// Store is where the keys are, such as a cfgstore.Store.
type Store interface {
	Get(key string) ([]byte, error)
	Set(key string, val []byte) error
	Delete(key string) error
}

// Remove deletes the keys in s that a predictable generator may have made, once
// in the life of the store, and returns how many there were. After an error it
// starts over at the next call, and the keys must not be used.
func Remove(s Store) (int, error) {
	switch _, err := s.Get(marker); {
	case err == nil:
		return 0, nil
	case !errors.Is(err, cfgstore.ErrNotFound):
		return 0, fmt.Errorf("weakkeys: %w", err)
	}
	n := 0
	for _, key := range made {
		if _, err := s.Get(key); errors.Is(err, cfgstore.ErrNotFound) {
			continue
		}
		if err := s.Delete(key); err != nil {
			return n, fmt.Errorf("weakkeys: delete %s: %w", key, err)
		}
		n++
	}
	if err := s.Set(marker, []byte("1")); err != nil {
		return n, fmt.Errorf("weakkeys: %w", err)
	}
	return n, nil
}
