// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package devcert

import (
	"crypto/mldsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"slices"
	"testing"

	"src.kyanite.computer/cairn/pkg/blobkv"
	"src.kyanite.computer/core/pqtls"
)

var errNotFound = errors.New("not found")

type memKV struct {
	m       map[string][]byte
	getFail error
	setFail error
}

func (k *memKV) Get(key string) ([]byte, error) {
	if k.getFail != nil {
		return nil, k.getFail
	}
	v, ok := k.m[key]
	if !ok {
		return nil, errNotFound
	}
	return slices.Clone(v), nil
}

func (k *memKV) Set(key string, val []byte) error {
	if k.setFail != nil {
		return k.setFail
	}
	if len(key)+len(val) > 256 {
		return errors.New("record too large")
	}
	k.m[key] = slices.Clone(val)
	return nil
}

func (k *memKV) Delete(key string) error { delete(k.m, key); return nil }

func newStore(t *testing.T, kv *memKV) *blobkv.Store {
	t.Helper()
	s, err := blobkv.New(blobkv.Config{KV: kv, IsNotFound: func(err error) bool { return errors.Is(err, errNotFound) }})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func leaf(t *testing.T, c tls.Certificate) *x509.Certificate {
	t.Helper()
	x, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestProvision(t *testing.T) {
	kv := &memKV{m: map[string][]byte{}}
	store := newStore(t, kv)
	cfg := Config{Store: store, Hosts: []string{"mj11-ec1-bmc"}}

	certs, res, err := Provision(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Generated != 2 || !res.Persisted || res.SaveErr != nil || res.Corrupt {
		t.Errorf("first boot: %+v", res)
	}
	if len(certs) != 2 {
		t.Fatalf("%d certificates, want 2", len(certs))
	}
	if _, ok := leaf(t, certs[0]).PublicKey.(*mldsa.PublicKey); !ok {
		t.Error("the first certificate is not ML-DSA")
	}
	if got := leaf(t, certs[1]).SignatureAlgorithm; got != x509.ECDSAWithSHA384 {
		t.Errorf("the second certificate is %v, want ECDSA with SHA-384", got)
	}
	for _, c := range certs {
		x := leaf(t, c)
		if x.Subject.CommonName != "mj11-ec1-bmc" {
			t.Errorf("common name %q", x.Subject.CommonName)
		}
		// A clock that is years off must not make the certificate look expired.
		if x.NotBefore.After(NotBefore) || x.NotAfter.Sub(x.NotBefore) < Validity {
			t.Errorf("validity %v to %v", x.NotBefore, x.NotAfter)
		}
	}

	// The second boot loads the same ones.
	again, res, err := Provision(cfg)
	if err != nil || res.Generated != 0 || !res.Persisted {
		t.Fatalf("second boot: %+v, %v", res, err)
	}
	for i := range certs {
		if !slices.Equal(certs[i].Certificate[0], again[i].Certificate[0]) {
			t.Errorf("certificate %d changed between boots", i)
		}
	}

	// They work as a pqtls server configuration.
	if _, err := pqtls.DefaultConfig().Server(again...); err != nil {
		t.Errorf("pqtls rejects them: %v", err)
	}
}

func TestProvisionWithoutStore(t *testing.T) {
	certs, res, err := Provision(Config{})
	if err != nil || len(certs) != 2 || res.Generated != 2 || res.Persisted {
		t.Errorf("Provision = %d certificates, %+v, %v", len(certs), res, err)
	}
}

func TestProvisionStoreFailures(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(kv *memKV, s *blobkv.Store)
		check  func(t *testing.T, res Result)
		wantOK bool
	}{
		{"saving fails", func(kv *memKV, _ *blobkv.Store) { kv.setFail = errors.New("flash is full") },
			func(t *testing.T, res Result) {
				if res.Persisted || res.SaveErr == nil || res.Generated != 2 {
					t.Errorf("%+v", res)
				}
			}, true},
		{"loading fails: nothing is saved over what may be there", func(kv *memKV, _ *blobkv.Store) { kv.getFail = errors.New("bus error") },
			func(t *testing.T, res Result) {
				if res.Persisted || res.SaveErr == nil || res.Generated != 2 {
					t.Errorf("%+v", res)
				}
			}, true},
		{"corrupt certificate is replaced", func(kv *memKV, s *blobkv.Store) {
			if err := s.Save(nameP384, []byte("not a certificate")); err != nil {
				panic(err)
			}
		}, func(t *testing.T, res Result) {
			if !res.Corrupt || res.Generated != 2 || !res.Persisted {
				t.Errorf("%+v", res)
			}
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kv := &memKV{m: map[string][]byte{}}
			s := newStore(t, kv)
			tt.setup(kv, s)
			certs, res, err := Provision(Config{Store: s})
			if (err == nil) != tt.wantOK || len(certs) != 2 {
				t.Fatalf("Provision = %d, %v", len(certs), err)
			}
			tt.check(t, res)
		})
	}
}

func TestEntropy(t *testing.T) {
	bad := errors.New("health test failed")
	_, _, err := Provision(Config{Entropy: func() error { return bad }})
	if !errors.Is(err, bad) {
		t.Errorf("Provision = %v, want the entropy error", err)
	}
	// Stored keys need no entropy.
	kv := &memKV{m: map[string][]byte{}}
	s := newStore(t, kv)
	if _, _, err := Provision(Config{Store: s}); err != nil {
		t.Fatal(err)
	}
	if _, res, err := Provision(Config{Store: s, Entropy: func() error { return bad }}); err != nil || res.Generated != 0 {
		t.Errorf("stored keys with bad entropy: %+v, %v", res, err)
	}
}

func TestDefaults(t *testing.T) {
	c := DefaultConfig()
	if !slices.Equal(c.Hosts, []string{"kyanite"}) || c.Entropy == nil {
		t.Errorf("DefaultConfig = %+v", c)
	}
}
