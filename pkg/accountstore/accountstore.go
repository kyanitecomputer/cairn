// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package accountstore serves the Redfish service of a device from its one
// account store, core/identity, so that Redfish, the web UI and SSH have the
// same accounts.
package accountstore

import (
	"context"
	"errors"
	"log/slog"

	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/redfish/auth"
)

// Store is an auth.AccountStore on an identity.Store.
type Store struct {
	ID *identity.Store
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
		by.Name, by.Gen = pr.Account.UserName, pr.Account.Generation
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
func (s Store) Policy() auth.Policy { return policy(s.ID.Policy()) }

// ChangePolicy implements auth.AccountStore.
func (s Store) ChangePolicy(ctx context.Context, fn func(*auth.Policy)) error {
	err := s.ID.UpdatePolicy(func(p *identity.Policy) {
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
	for _, a := range s.ID.List() {
		out = append(out, account(a))
	}
	return out
}

// Get implements auth.AccountStore.
func (s Store) Get(name string) (auth.Account, bool) {
	a, ok := s.ID.Get(name)
	return account(a), ok
}

// Locked implements auth.AccountStore.
func (s Store) Locked(name string) bool { return s.ID.Locked(name) }

// Login implements auth.AccountStore.
func (s Store) Login(ctx context.Context, name, password string) (auth.Account, error) {
	a, err := s.ID.Authenticate(name, password, auth.SourceFrom(ctx))
	return account(a), fail(err, name, false)
}

// CreateAccount implements auth.AccountStore.
func (s Store) CreateAccount(ctx context.Context, req auth.NewAccount) error {
	_, err := s.ID.Create(identity.NewAccount{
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
	b, a, err := s.ID.Update(name, e, actor(ctx))
	return account(b), account(a), fail(err, name, false)
}

// DeleteAccount implements auth.AccountStore.
func (s Store) DeleteAccount(ctx context.Context, name string) error {
	return fail(s.ID.Delete(name, actor(ctx)), name, true)
}
