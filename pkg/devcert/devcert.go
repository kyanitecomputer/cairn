// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package devcert provides the self-signed TLS certificates of a BMC: an
// ML-DSA-65 one for clients that verify post-quantum signatures and a P-384
// ECDSA one for the others, as core/pqtls serves them.
//
// The certificates are made at the first boot and kept in a [blobkv.Store]
// when there is a persistent one, so that clients can pin them. Without a
// store they are made at every boot, and [Result.Persisted] says so for the
// caller to warn about it.
//
// The BMC has no trustworthy clock at boot, so the validity does not start at
// the time of the device but at a fixed date in the past, and lasts long
// enough that a clock that is far off does not make the certificates look
// expired to a client: a client that pins a certificate must not have to
// replace it when the BMC's clock is set.
package devcert

import (
	"crypto/tls"
	"errors"
	"fmt"
	"slices"
	"time"

	"src.kyanite.computer/cairn/pkg/blobkv"
	"src.kyanite.computer/core/pqtls"
)

// The names of the stored values.
const (
	nameP384  = "dev.tls.p384"
	nameMLDSA = "dev.tls.mldsa65"
)

// Validity of the certificates, from [NotBefore].
const Validity = 25 * 365 * 24 * time.Hour

// NotBefore is the start of the validity of every generated certificate.
var NotBefore = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

// Config configures [Provision].
type Config struct {
	// Store keeps the certificates; nil makes them at every boot.
	Store *blobkv.Store
	// Hosts are the names and addresses of the certificates; the first is
	// the common name. Browsers warn on a self-signed certificate whatever
	// they hold, so the host name is what a person reads in the warning.
	Hosts []string
	// Entropy reports whether the random number generator is healthy
	// enough to make keys. Nil means it is. Keys are not made while it
	// returns an error.
	Entropy func() error
}

// DefaultConfig returns a configuration without a store, for the caller to
// fill in.
func DefaultConfig() Config {
	var c Config
	_ = c.Normalize()
	return c
}

// Normalize fills unset fields with their defaults and reports whether the
// configuration is usable.
func (c *Config) Normalize() error {
	if c.Entropy == nil {
		c.Entropy = func() error { return nil }
	}
	if len(c.Hosts) == 0 {
		c.Hosts = []string{"kyanite"}
	}
	return nil
}

// Result tells what [Provision] did.
type Result struct {
	// Generated is the number of certificates made this time.
	Generated int
	// Persisted is whether the certificates are in a store that keeps them.
	// It is false without a store and when saving failed, see SaveErr.
	Persisted bool
	// SaveErr is why a generated certificate could not be saved, if so.
	SaveErr error
	// Corrupt is set when a stored certificate was unreadable and replaced.
	Corrupt bool
}

// Provision returns the certificates to serve with, in the order pqtls
// takes them, loading or making each.
func Provision(cfg Config) ([]tls.Certificate, Result, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, Result{}, err
	}
	res := Result{Persisted: cfg.Store != nil}
	var certs []tls.Certificate
	for _, k := range []struct {
		name string
		key  pqtls.KeyType
	}{{nameMLDSA, pqtls.MLDSA65}, {nameP384, pqtls.ECDSAP384}} {
		c, err := one(cfg, k.name, k.key, &res)
		if err != nil {
			return nil, res, err
		}
		certs = append(certs, c)
	}
	return certs, res, nil
}

func one(cfg Config, name string, key pqtls.KeyType, res *Result) (tls.Certificate, error) {
	if cfg.Store != nil {
		pemData, err := cfg.Store.Load(name)
		switch {
		case err == nil && pemData != nil:
			if c, perr := tls.X509KeyPair(pemData, pemData); perr == nil {
				return c, nil
			}
			res.Corrupt = true
		case errors.Is(err, blobkv.ErrCorrupt):
			res.Corrupt = true
		case err != nil:
			// A store that cannot be read may still hold the certificate:
			// a new one would be saved over it, so make none that outlives
			// this boot.
			res.Persisted = false
			res.SaveErr = err
			return generate(cfg, key, res)
		}
	}
	c, pemData, err := make1(cfg, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	res.Generated++
	if cfg.Store != nil && res.SaveErr == nil {
		if err := cfg.Store.Save(name, pemData); err != nil {
			res.Persisted, res.SaveErr = false, err
		}
	}
	return c, nil
}

// generate makes a certificate that is not saved.
func generate(cfg Config, key pqtls.KeyType, res *Result) (tls.Certificate, error) {
	c, _, err := make1(cfg, key)
	if err == nil {
		res.Generated++
	}
	return c, err
}

// make1 makes a certificate and returns it with the PEM of the certificate
// and key, in that order, in one value.
func make1(cfg Config, key pqtls.KeyType) (tls.Certificate, []byte, error) {
	if err := cfg.Entropy(); err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("devcert: no keys without entropy: %w", err)
	}
	cc := pqtls.DefaultCertConfig(cfg.Hosts...)
	cc.Key = key
	cc.Validity = Validity + time.Hour
	cc.Now = func() time.Time { return NotBefore.Add(time.Hour) }
	certPEM, keyPEM, err := pqtls.GenerateSelfSigned(cc)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("devcert: %v certificate: %w", key, err)
	}
	pemData := slices.Concat(certPEM, keyPEM)
	c, err := tls.X509KeyPair(pemData, pemData)
	return c, pemData, err
}
