// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package accountstore

import (
	"errors"
	"testing"

	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/core/passhash"
	"src.kyanite.computer/redfish/auth"
	"src.kyanite.computer/redfish/auth/authtest"
)

func newStore(t *testing.T) (Store, *identity.Memory) {
	t.Helper()
	h, err := passhash.New(passhash.Config{Time: 1, MemoryKiB: 64})
	if err != nil {
		t.Fatal(err)
	}
	mem := &identity.Memory{}
	cfg := identity.DefaultConfig()
	cfg.Storage, cfg.Hasher = mem, h
	id, err := identity.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return Store{id}, mem
}

func TestAccountStore(t *testing.T) {
	authtest.Run(t, func(t *testing.T) auth.AccountStore {
		s, _ := newStore(t)
		return s
	})
}

func TestStorageFailure(t *testing.T) {
	authtest.RunFailure(t, func(t *testing.T) (auth.AccountStore, func()) {
		s, mem := newStore(t)
		return s, func() { mem.FailWith(errors.New("flash write error")) }
	})
}
