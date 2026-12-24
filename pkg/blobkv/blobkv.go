// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package blobkv stores values of any size in a key-value store whose records
// must be small, such as core/cfgstore, where a record has to fit one flash
// page. An account database or a TLS certificate is several pages.
//
// A value is split into chunks under keys of its own generation, and a head
// record that names the generation, the number of chunks and a SHA-256 of
// the whole value is written last. The head is a single record, so a save
// either completes or leaves the previous value in place: a power cut
// between the chunks and the head leaves chunks that nothing refers to,
// which the next save of the same name overwrites. One after the head leaves
// the chunks of the previous value, which may be a private key or password
// hashes: [New] and every save delete what no head refers to.
package blobkv

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// KV is the key-value store the values are kept in. Keys that end in two
// numbers, as in "name.3.0", are taken for the chunks of a value: nothing else
// may be stored under such a key.
type KV interface {
	Get(key string) ([]byte, error)
	Keys() ([]string, error)
	Set(key string, val []byte) error
	Delete(key string) error
}

// DefaultChunkSize is the default size of a chunk: a record of it, with its
// key, fits the 256-byte page of common SPI NOR parts.
const DefaultChunkSize = 160

// maxChunks bounds what a head may claim, so that a corrupt one cannot make
// a load read without end. At the default chunk size it is 64 KiB.
const maxChunks = 512

// Errors returned by the store.
var (
	// ErrCorrupt reports a stored value that does not match its head. The
	// value is not treated as absent: callers must not overwrite what they
	// could not read without deciding to.
	ErrCorrupt = errors.New("blobkv: stored value is corrupt")
	// ErrTooLarge reports a value of more than the chunks a head may name.
	ErrTooLarge = errors.New("blobkv: value too large")
	// ErrBadConfig reports a [Config] that [Config.Normalize] rejects.
	ErrBadConfig = errors.New("blobkv: bad config")
)

// Config configures a [Store].
type Config struct {
	// KV is the store. Required.
	KV KV
	// IsNotFound reports whether an error of KV.Get says the key does not
	// exist, as opposed to the store failing. Required: a store that
	// cannot tell must not be taken for an empty one.
	IsNotFound func(error) bool
	// ChunkSize is the size of the chunks. Default [DefaultChunkSize].
	ChunkSize int
}

// DefaultConfig returns a configuration with the default chunk size; the
// caller sets KV and IsNotFound.
func DefaultConfig() Config {
	var c Config
	_ = c.Normalize()
	return c
}

// Normalize fills unset fields with their defaults and reports whether the
// configuration is usable.
func (c *Config) Normalize() error {
	if c.ChunkSize == 0 {
		c.ChunkSize = DefaultChunkSize
	}
	switch {
	case c.KV == nil:
		return fmt.Errorf("%w: no store", ErrBadConfig)
	case c.IsNotFound == nil:
		return fmt.Errorf("%w: no way to tell a missing key", ErrBadConfig)
	case c.ChunkSize < 16:
		return fmt.Errorf("%w: chunk size %d", ErrBadConfig, c.ChunkSize)
	}
	return nil
}

// Store keeps named values in a KV.
type Store struct {
	cfg Config
}

// New returns a store for cfg, which it normalizes first. It deletes the chunks
// that an interrupted save or delete left.
func New(cfg Config) (*Store, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	s := &Store{cfg: cfg}
	s.sweep("")
	return s, nil
}

type head struct {
	gen    uint64
	chunks int
	size   int
	sum    string
}

func (h head) String() string {
	return fmt.Sprintf("blob1 %d %d %d %s", h.gen, h.chunks, h.size, h.sum)
}

func parseHead(b []byte) (head, bool) {
	f := strings.Fields(string(b))
	if len(f) != 5 || f[0] != "blob1" {
		return head{}, false
	}
	gen, err1 := strconv.ParseUint(f[1], 10, 64)
	n, err2 := strconv.Atoi(f[2])
	size, err3 := strconv.Atoi(f[3])
	if err1 != nil || err2 != nil || err3 != nil || n < 0 || n > maxChunks || size < 0 || len(f[4]) != 2*sha256.Size {
		return head{}, false
	}
	return head{gen, n, size, f[4]}, true
}

func chunkKey(name string, gen uint64, i int) string {
	return fmt.Sprintf("%s.%d.%d", name, gen, i)
}

// parseChunkKey is the reverse of chunkKey, false for a key that is not one.
func parseChunkKey(key string) (name string, gen uint64, i int, ok bool) {
	rest, last, ok1 := cutLast(key)
	name, mid, ok2 := cutLast(rest)
	gen, err1 := strconv.ParseUint(mid, 10, 64)
	i, err2 := strconv.Atoi(last)
	ok = ok1 && ok2 && err1 == nil && err2 == nil && name != "" && chunkKey(name, gen, i) == key
	return name, gen, i, ok
}

func cutLast(s string) (before, after string, ok bool) {
	i := strings.LastIndexByte(s, '.')
	if i < 0 {
		return "", "", false
	}
	return s[:i], s[i+1:], true
}

// sweep deletes the chunks of name, or of every name if it is empty, that no
// head refers to. A failure leaves them for the next time, which is not worth
// failing for. Those of a head that cannot be read stay: they may be all that
// is left of a value.
func (s *Store) sweep(name string) {
	keys, err := s.cfg.KV.Keys()
	if err != nil {
		return
	}
	type entry struct {
		h     head
		known bool
	}
	heads := make(map[string]entry)
	for _, k := range keys {
		n, gen, i, ok := parseChunkKey(k)
		if !ok || name != "" && n != name {
			continue
		}
		e, seen := heads[n]
		if !seen {
			h, _, err := s.readHead(n)
			e = entry{h, err == nil}
			heads[n] = e
		}
		if e.known && (gen != e.h.gen || i >= e.h.chunks) {
			_ = s.cfg.KV.Delete(k)
		}
	}
}

// readHead returns the head of name, false if there is none.
func (s *Store) readHead(name string) (head, bool, error) {
	b, err := s.cfg.KV.Get(name)
	if err != nil {
		if s.cfg.IsNotFound(err) {
			return head{}, false, nil
		}
		return head{}, false, fmt.Errorf("blobkv: read %s: %w", name, err)
	}
	h, ok := parseHead(b)
	if !ok {
		return head{}, false, fmt.Errorf("%w: %s has no valid head", ErrCorrupt, name)
	}
	return h, true, nil
}

// Load returns the value saved under name, or nil and no error when there is
// none. A value whose chunks are missing or do not add up gives ErrCorrupt.
func (s *Store) Load(name string) ([]byte, error) {
	h, ok, err := s.readHead(name)
	if err != nil || !ok {
		return nil, err
	}
	// The head comes from the flash: do not allocate what it only claims.
	out := make([]byte, 0, min(h.size, h.chunks*s.cfg.ChunkSize))
	for i := range h.chunks {
		c, err := s.cfg.KV.Get(chunkKey(name, h.gen, i))
		if err != nil {
			if s.cfg.IsNotFound(err) {
				return nil, fmt.Errorf("%w: %s chunk %d is missing", ErrCorrupt, name, i)
			}
			return nil, fmt.Errorf("blobkv: read %s chunk %d: %w", name, i, err)
		}
		out = append(out, c...)
	}
	sum := sha256.Sum256(out)
	if len(out) != h.size || hex.EncodeToString(sum[:]) != h.sum {
		return nil, fmt.Errorf("%w: %s does not match its head", ErrCorrupt, name)
	}
	return out, nil
}

// Save stores data under name. When it fails, Load still returns the value
// saved before. An empty value is stored as such, not as an absent one.
func (s *Store) Save(name string, data []byte) error {
	n := (len(data) + s.cfg.ChunkSize - 1) / s.cfg.ChunkSize
	if n > maxChunks {
		return fmt.Errorf("%w: %d bytes", ErrTooLarge, len(data))
	}
	old, had, err := s.readHead(name)
	if err != nil && !errors.Is(err, ErrCorrupt) {
		return err
	}
	// A corrupt head is replaced: the caller has the new value in hand.
	gen := uint64(1)
	if had {
		gen = old.gen + 1
	}
	for i := range n {
		c := data[i*s.cfg.ChunkSize : min((i+1)*s.cfg.ChunkSize, len(data))]
		if err := s.cfg.KV.Set(chunkKey(name, gen, i), bytes.Clone(c)); err != nil {
			return fmt.Errorf("blobkv: write %s chunk %d: %w", name, i, err)
		}
	}
	sum := sha256.Sum256(data)
	h := head{gen: gen, chunks: n, size: len(data), sum: hex.EncodeToString(sum[:])}
	if err := s.cfg.KV.Set(name, []byte(h.String())); err != nil {
		return fmt.Errorf("blobkv: write %s: %w", name, err)
	}
	s.sweep(name)
	return nil
}

// Delete removes the value saved under name.
func (s *Store) Delete(name string) error {
	_, ok, err := s.readHead(name)
	if err != nil && !errors.Is(err, ErrCorrupt) || !ok && err == nil {
		return err
	}
	if derr := s.cfg.KV.Delete(name); derr != nil && !s.cfg.IsNotFound(derr) {
		return fmt.Errorf("blobkv: delete %s: %w", name, derr)
	}
	s.sweep(name)
	return nil
}

// Value is one name of a store, as the Load and Save of an account database
// or another single value that wants a small interface.
type Value struct {
	Store *Store
	Name  string
}

// Load returns the value, nil when none is stored.
func (v Value) Load() ([]byte, error) { return v.Store.Load(v.Name) }

// Save replaces the value.
func (v Value) Save(data []byte) error { return v.Store.Save(v.Name, data) }
