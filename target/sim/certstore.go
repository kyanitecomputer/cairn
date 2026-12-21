// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build linux

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"src.kyanite.computer/core/pqtls"
)

// certStore keeps the device certificates and their keys in files of one
// directory, so that they outlive the simulator and a browser exception for
// them stays valid.
type certStore struct {
	dir string
}

var _ pqtls.Store = certStore{}

// certSuffix ends the name of a file of the store.
const certSuffix = ".pem"

func (s certStore) path(key string) (string, error) {
	if key == "" || strings.ContainsAny(key, `/\`) || key == "." || key == ".." {
		return "", fmt.Errorf("certificate store: bad key %q", key)
	}
	return filepath.Join(s.dir, key+certSuffix), nil
}

// Get returns the value of key, nil if there is none.
func (s certStore) Get(key string) ([]byte, error) {
	p, err := s.path(key)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// Set stores val under key and clears the key for an empty val. The private
// key is in the value, so the file is readable by its owner only.
func (s certStore) Set(key string, val []byte) error {
	p, err := s.path(key)
	if err != nil {
		return err
	}
	if len(val) == 0 {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return writeFile(p, val, 0o600)
}

// writeFile writes data to name so that a reader sees all of it or nothing,
// creating the directory for it.
func writeFile(name string, data []byte, perm fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(name), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}
