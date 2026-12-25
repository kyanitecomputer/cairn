// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package accountstore

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/core/passhash"
	"src.kyanite.computer/redfish/auth"
	"src.kyanite.computer/redfish/auth/authtest"
	"src.kyanite.computer/redfish/server"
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
	return New(id, func(identity.Event) {}), mem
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

func TestTooManyChanges(t *testing.T) {
	err := changeFailed(fmt.Errorf("change: %w", &identity.ThrottledError{RetryAfter: time.Minute}), "op")
	se, ok := errors.AsType[*server.Error](err)
	if !ok || se.Status != http.StatusServiceUnavailable || se.RetryAfter != time.Minute {
		t.Errorf("error %#v, want 503 with a time to retry", err)
	}
	if err := changeFailed(identity.ErrForbidden, "op"); errors.Is(err, se) || err == nil {
		t.Errorf("another error: %v", err)
	}
}
