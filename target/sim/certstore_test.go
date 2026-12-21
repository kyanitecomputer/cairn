// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build linux

package main

import (
	"bytes"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

func TestCertStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache", "cairn-sim")
	s := certStore{dir: dir}

	if got, err := s.Get("dev.tls.p384"); got != nil || err != nil {
		t.Fatalf("Get of a missing key = %q, %v", got, err)
	}
	if err := s.Set("dev.tls.p384", nil); err != nil {
		t.Fatalf("clearing a missing key: %v", err)
	}
	for _, val := range [][]byte{[]byte("first"), []byte("second, longer")} {
		if err := s.Set("dev.tls.p384", val); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Get("dev.tls.p384"); !bytes.Equal(got, val) || err != nil {
			t.Fatalf("Get = %q, %v, want %q", got, err, val)
		}
	}
	st, err := os.Stat(filepath.Join(dir, "dev.tls.p384.pem"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("file %v, %v, want mode 0600", st, err)
	}
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("directory %v, %v, want mode 0700", st, err)
	}
	if err := s.Set("dev.tls.p384", nil); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get("dev.tls.p384"); got != nil || err != nil {
		t.Fatalf("Get of a cleared key = %q, %v", got, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 0 {
		t.Errorf("files left: %v", left)
	}
}

func TestCertStoreKeys(t *testing.T) {
	s := certStore{dir: t.TempDir()}
	for _, key := range []string{"", ".", "..", "a/b", `a\b`, "../escape"} {
		t.Run(key, func(t *testing.T) {
			if err := s.Set(key, []byte("x")); err == nil {
				t.Error("Set accepted the key")
			}
			if _, err := s.Get(key); err == nil {
				t.Error("Get accepted the key")
			}
		})
	}
}

func TestWriteCA(t *testing.T) {
	cert := func(name string) []byte {
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte(name)})
	}
	key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("secret")})
	for _, tc := range []struct {
		name  string
		files map[string][]byte
		want  []byte
	}{
		{"certificate and key in one file", map[string][]byte{"a.pem": append(cert("one"), key...)}, cert("one")},
		{"two files", map[string][]byte{"a.pem": cert("one"), "b.pem": cert("two")}, append(cert("one"), cert("two")...)},
		{"other files are left alone", map[string][]byte{"a.pem": cert("one"), "notes.txt": cert("two")}, cert("one")},
		{"nothing", map[string][]byte{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, data := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out := filepath.Join(t.TempDir(), "ca.pem")
			if err := writeCA(dir, out); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(out)
			if err != nil || !bytes.Equal(got, tc.want) {
				t.Errorf("bundle %q, %v, want %q", got, err, tc.want)
			}
			if bytes.Contains(got, []byte("secret")) {
				t.Error("the bundle has a key")
			}
		})
	}
	if err := writeCA("", filepath.Join(t.TempDir(), "ca.pem")); err == nil {
		t.Error("writeCA without a directory succeeded")
	}
}
