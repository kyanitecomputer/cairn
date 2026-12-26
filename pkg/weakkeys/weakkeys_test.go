// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package weakkeys

import (
	"errors"
	"testing"

	"src.kyanite.computer/core/cfgstore"
)

func set(t *testing.T, s Store, key string) {
	t.Helper()
	if err := s.Set(key, []byte("x")); err != nil {
		t.Fatal(err)
	}
}

func has(t *testing.T, s Store, key string) bool {
	t.Helper()
	_, err := s.Get(key)
	if err != nil && !errors.Is(err, cfgstore.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

func TestRemove(t *testing.T) {
	s, err := cfgstore.OpenRAM(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	set(t, s, "ssh.host_key_ecdsa_p384")
	set(t, s, "web.tls_key")
	set(t, s, "sys.hostname")

	if n, err := Remove(s); n != 2 || err != nil {
		t.Fatalf("Remove = %d, %v, want 2 keys", n, err)
	}
	if has(t, s, "ssh.host_key_ecdsa_p384") || has(t, s, "web.tls_key") {
		t.Error("a weak key is still stored")
	}
	if !has(t, s, "sys.hostname") {
		t.Error("a setting was deleted")
	}

	set(t, s, "ssh.host_key_ecdsa_p384")
	if n, err := Remove(s); n != 0 || err != nil {
		t.Fatalf("second Remove = %d, %v", n, err)
	}
	if !has(t, s, "ssh.host_key_ecdsa_p384") {
		t.Error("a key made afterwards was deleted")
	}
}

// failing is a Store that does not delete.
type failing struct{ Store }

var errDelete = errors.New("flash error")

func (failing) Delete(string) error { return errDelete }

func TestRemoveStartsOverAfterAnError(t *testing.T) {
	s, err := cfgstore.OpenRAM(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	set(t, s, "web.tls_key")
	if _, err := Remove(failing{s}); !errors.Is(err, errDelete) {
		t.Fatalf("Remove = %v, want %v", err, errDelete)
	}
	if n, err := Remove(s); n != 1 || err != nil {
		t.Fatalf("Remove after an error = %d, %v", n, err)
	}
}
