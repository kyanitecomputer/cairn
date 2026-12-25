// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package accountstore

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/redfish/auth"
)

// Limits of the verified Basic passwords.
const (
	// BasicLifetime is how long after its check a Basic password is taken
	// without another one. Use does not extend it.
	BasicLifetime = time.Minute
	// maxVerified bounds the accounts that have one.
	maxVerified = 8
)

type basicKey struct{}

// Basic wraps the Redfish handler so that Login knows the requests with Basic
// credentials, the only ones that may be answered from an earlier check.
// Logging in to a session is not one of them, whatever credentials its
// request carries.
func Basic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, basic := r.BasicAuth()
		if basic && (r.Method != http.MethodPost || strings.TrimSuffix(r.URL.Path, "/") != auth.SessionsURI) {
			r = r.WithContext(context.WithValue(r.Context(), basicKey{}, true))
		}
		next.ServeHTTP(w, r)
	})
}

// isBasic reports whether ctx is of a request that is being authenticated
// with Basic credentials. Once it is, the request has a Principal, and a
// further password it brings, to change it, is always checked.
func isBasic(ctx context.Context) bool {
	_, authenticated := auth.PrincipalFrom(ctx)
	return ctx.Value(basicKey{}) != nil && !authenticated
}

type digest = [sha256.Size]byte

// verified remembers the Basic passwords that were right in the last
// BasicLifetime, as a client sends one with every request and a check takes
// about 2 s on the AST2500. It has a keyed digest of name and password, not
// the password, and only in RAM.
//
// It is not told what changes an account: every hit asks the store whether
// the login still stands, so a check that ends after a change leaves nothing
// that could be used. A name or address that is throttled gets no hit, as
// guesses would otherwise be free.
type verified struct {
	id    *identity.Store
	audit func(identity.Event)
	key   [sha256.Size]byte

	mu      sync.Mutex
	entries map[string]entry // by user name
	checks  map[digest]*check
}

// entry is the last right password of an account.
type entry struct {
	sum     digest
	acc     identity.Account
	since   time.Time // before the check, for Recheck
	checked time.Time // after it
	// sources are the addresses whose login the log has, at most maxSources.
	sources []string
}

// check is one that is running. ok and entry are set before done is closed.
type check struct {
	done  chan struct{}
	ok    bool
	entry entry
}

func newVerified(id *identity.Store, audit func(identity.Event)) *verified {
	v := &verified{id: id, audit: audit, entries: map[string]entry{}, checks: map[digest]*check{}}
	_, _ = rand.Read(v.key[:])
	return v
}

func (v *verified) digest(name, password string) (sum digest) {
	m := hmac.New(sha256.New, v.key[:])
	for _, s := range []string{name, password} {
		_ = binary.Write(m, binary.BigEndian, uint64(len(s)))
		m.Write([]byte(s))
	}
	m.Sum(sum[:0])
	return sum
}

// login is Authenticate, less the check of a password that was right within
// BasicLifetime or is being checked for another request.
func (v *verified) login(ctx context.Context, name, password, source string) (identity.Account, error) {
	if v.id.Throttled(name, source) {
		return v.id.Authenticate(name, password, source)
	}
	sum := v.digest(name, password)
	v.mu.Lock()
	if acc, ok := v.hit(name, sum); ok {
		v.mu.Unlock()
		v.report(acc.Name, source)
		return acc, nil
	}
	if c := v.checks[sum]; c != nil {
		v.mu.Unlock()
		return v.join(ctx, c, name, password, source)
	}
	c := &check{done: make(chan struct{})}
	v.checks[sum] = c
	v.mu.Unlock()

	// Deferred, so that a panic does not leave the others waiting.
	defer func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		delete(v.checks, sum)
		if c.ok {
			v.put(c.entry)
		}
		close(c.done)
	}()
	since := time.Now()
	acc, err := v.id.Authenticate(name, password, source)
	c.ok = err == nil && !acc.MustChange
	c.entry = entry{sum: sum, acc: acc, since: since, checked: time.Now(), sources: []string{identity.SourceKey(source)}}
	return acc, err
}

// join waits for the check c of the same name and password. Only a success
// is shared: a wrong password is checked and counted for every request that
// brings it.
func (v *verified) join(ctx context.Context, c *check, name, password, source string) (identity.Account, error) {
	select {
	case <-c.done:
	case <-ctx.Done():
		return identity.Account{}, identity.ErrBusy // nobody reads the answer
	}
	if c.ok && !v.id.Throttled(name, source) {
		if acc, ok := v.id.Recheck(c.entry.acc, c.entry.since); ok {
			v.report(acc.Name, source)
			return acc, nil
		}
	}
	return v.id.Authenticate(name, password, source)
}

// report tells of a login that the store did not see, if it is the first of the
// account from that address since the password was checked.
func (v *verified) report(name, source string) {
	key := identity.SourceKey(source)
	v.mu.Lock()
	e, ok := v.entries[name]
	known := slices.Contains(e.sources, key)
	if ok && !known && len(e.sources) < maxSources {
		e.sources = append(e.sources, key)
		v.entries[name] = e
	}
	v.mu.Unlock()
	if !known {
		v.audit(identity.Event{Time: time.Now(), Kind: identity.EventLogin, Subject: name, Source: source})
	}
}

// hit returns the account of name if sum is that of its remembered password.
// It asks the store before it compares, so that the time it takes does not
// depend on the password. v.mu must be held.
func (v *verified) hit(name string, sum digest) (identity.Account, bool) {
	now := time.Now()
	for n, e := range v.entries {
		if now.Sub(e.checked) >= BasicLifetime {
			delete(v.entries, n)
		}
	}
	e, ok := v.entries[name]
	if !ok {
		return identity.Account{}, false
	}
	acc, ok := v.id.Recheck(e.acc, e.since)
	if !ok {
		delete(v.entries, name)
	}
	return acc, hmac.Equal(e.sum[:], sum[:]) && ok
}

// put remembers e, in place of the oldest entry if there are too many. v.mu
// must be held.
func (v *verified) put(e entry) {
	// Not the name of the request: it is a part of the credentials, which
	// would stay in memory with it.
	name := e.acc.Name
	if _, ok := v.entries[name]; !ok && len(v.entries) >= maxVerified {
		oldest := ""
		for n, o := range v.entries {
			if oldest == "" || o.checked.Before(v.entries[oldest].checked) {
				oldest = n
			}
		}
		delete(v.entries, oldest)
	}
	v.entries[name] = e
}
