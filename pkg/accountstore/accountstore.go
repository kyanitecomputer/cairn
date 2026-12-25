// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package accountstore serves the Redfish service of a device from its one
// account store, core/identity, so that Redfish, the web UI and SSH have the
// same accounts.
//
// A password check takes about 2 s on the AST2500, and a client with Basic
// authentication needs one for every request. A password that was right is
// therefore taken without another check for BasicLifetime, one minute, unless
// its account changes or is locked meanwhile. Clients that send more than a
// few requests should log in to a session.
package accountstore

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/redfish/auth"
	"src.kyanite.computer/redfish/odata"
	"src.kyanite.computer/redfish/server"
)

// Store is an auth.AccountStore on an identity.Store. New makes one.
type Store struct {
	id       *identity.Store
	verified *verified
}

// New returns the Store on id. Its Login remembers right passwords only for
// requests that went through Basic. The Config.Now of id must be time.Now, as
// the Store compares its own times with those of id. audit gets the logins that
// id does not see because the password is remembered.
func New(id *identity.Store, audit func(identity.Event)) Store {
	return Store{id: id, verified: newVerified(id, audit)}
}

var _ auth.AccountStore = Store{}

func account(a identity.Account) auth.Account {
	return auth.Account{
		UserName:               a.Name,
		RoleID:                 string(a.Role),
		Enabled:                a.Enabled,
		PasswordChangeRequired: a.MustChange,
		Generation:             a.Gen,
	}
}

// actor is who the request of ctx is: the account the service authorized it
// with, as it was then, or the device itself when there is none.
func actor(ctx context.Context) identity.Actor {
	by := identity.Actor{Source: auth.SourceFrom(ctx)}
	if pr, ok := auth.PrincipalFrom(ctx); ok {
		by.Name, by.Gen, by.Session = pr.Account.UserName, pr.Account.Generation, pr.SessionID
	}
	return by
}

// fail turns an error of the identity store into the error the service
// answers with. name is the account the call was about. What is left is a
// failure of the storage, which the client only sees as a 500: the log says
// what it was.
func fail(err error, name string, deleting bool) error {
	if err == nil {
		return nil
	}
	if te, ok := errors.AsType[*identity.ThrottledError](err); ok {
		return &auth.ThrottledError{RetryAfter: te.RetryAfter}
	}
	switch {
	case errors.Is(err, identity.ErrInvalidLogin):
		return auth.InvalidLogin()
	case errors.Is(err, identity.ErrBusy):
		return auth.ErrBusy
	case errors.Is(err, identity.ErrInvalid):
		return auth.InvalidValue(err.Error())
	case errors.Is(err, identity.ErrNotFound):
		return auth.NoSuchAccount(name)
	case errors.Is(err, identity.ErrExists), errors.Is(err, identity.ErrDamaged):
		return auth.AccountExists(name)
	case errors.Is(err, identity.ErrLimit):
		return auth.AccountLimit(err.Error())
	case errors.Is(err, identity.ErrLastAdmin):
		return auth.LastAdministrator(deleting)
	case errors.Is(err, identity.ErrForbidden):
		return auth.Forbidden(err.Error())
	case errors.Is(err, identity.ErrSuperseded):
		return auth.Superseded()
	}
	slog.Error("account store failed", slog.String(keys.Component, "identity"), "err", err)
	return err
}

func policy(p identity.Policy) auth.Policy {
	return auth.Policy{
		MinPasswordLength:        p.MinPasswordLength,
		MaxPasswordLength:        p.MaxPasswordLength,
		LockoutThreshold:         p.LockoutThreshold,
		LockoutDuration:          p.LockoutDuration,
		LockoutCounterResetAfter: p.LockoutCounterResetAfter,
		BasicAuth:                auth.BasicAuth(p.Basic),
		SessionTimeout:           p.SessionTimeout,
	}
}

// Policy implements auth.AccountStore.
func (s Store) Policy() auth.Policy { return policy(s.id.Policy()) }

// ChangePolicy implements auth.AccountStore.
func (s Store) ChangePolicy(ctx context.Context, fn func(*auth.Policy)) error {
	err := s.id.UpdatePolicy(func(p *identity.Policy) {
		ap := policy(*p)
		fn(&ap)
		p.MinPasswordLength, p.MaxPasswordLength = ap.MinPasswordLength, ap.MaxPasswordLength
		p.LockoutThreshold, p.LockoutDuration, p.LockoutCounterResetAfter = ap.LockoutThreshold, ap.LockoutDuration, ap.LockoutCounterResetAfter
		p.Basic, p.SessionTimeout = identity.BasicAuth(ap.BasicAuth), ap.SessionTimeout
	}, actor(ctx))
	return fail(err, "", false)
}

// List implements auth.AccountStore.
func (s Store) List() []auth.Account {
	var out []auth.Account
	for _, a := range s.id.List() {
		out = append(out, account(a))
	}
	return out
}

// Get implements auth.AccountStore.
func (s Store) Get(name string) (auth.Account, bool) {
	a, ok := s.id.Get(name)
	return account(a), ok
}

// Locked implements auth.AccountStore.
func (s Store) Locked(name string) bool { return s.id.Locked(name) }

// Login implements auth.AccountStore.
func (s Store) Login(ctx context.Context, name, password string) (auth.Account, error) {
	source := auth.SourceFrom(ctx)
	if isBasic(ctx) {
		a, err := s.verified.login(ctx, name, password, source)
		return account(a), fail(err, name, false)
	}
	a, err := s.id.Authenticate(name, password, source)
	return account(a), fail(err, name, false)
}

// CreateAccount implements auth.AccountStore.
func (s Store) CreateAccount(ctx context.Context, req auth.NewAccount) error {
	_, err := s.id.Create(identity.NewAccount{
		Name: req.UserName, Password: req.Password, Role: identity.Role(req.RoleID),
		Disabled: req.Disabled, MustChange: req.PasswordChangeRequired,
	}, actor(ctx))
	return fail(err, req.UserName, false)
}

// ChangeAccount implements auth.AccountStore.
func (s Store) ChangeAccount(ctx context.Context, name string, req auth.AccountChange) (before, after auth.Account, err error) {
	e := identity.Edit{Enabled: req.Enabled, Password: req.Password, MustChange: req.PasswordChangeRequired, Unlock: req.Unlock}
	if req.RoleID != nil {
		e.Role = new(identity.Role(*req.RoleID))
	}
	b, a, err := s.id.Update(name, e, actor(ctx))
	return account(b), account(a), changeFailed(err, name)
}

// changeFailed is fail for a change of an account. One that is throttled is not
// a failed login, but an account that changed its own password too often.
func changeFailed(err error, name string) error {
	te, ok := errors.AsType[*identity.ThrottledError](err)
	if !ok {
		return fail(err, name, false)
	}
	return &server.Error{
		Status:     http.StatusServiceUnavailable,
		MessageID:  odata.MsgServiceTemporarilyUnavailable,
		Message:    "The service is temporarily unavailable. The account changed its password too often; retry later.",
		RetryAfter: te.RetryAfter,
	}
}

// DeleteAccount implements auth.AccountStore.
func (s Store) DeleteAccount(ctx context.Context, name string) error {
	return fail(s.id.Delete(name, actor(ctx)), name, true)
}
