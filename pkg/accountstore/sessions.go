// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package accountstore

import (
	"context"

	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/core/session"
	"src.kyanite.computer/redfish/auth"
	"src.kyanite.computer/redfish/gen"
)

// Sessions is an auth.SessionStore on the session table of the device, whose
// accounts are those of the Store that the service has.
type Sessions struct {
	Table *session.Table
}

var _ auth.SessionStore = Sessions{}

func exported(s session.Session) auth.Session {
	t := gen.SessionTypesRedfish
	if s.Kind == session.Web {
		t = gen.SessionTypesWebUI
	}
	return auth.Session{ID: s.ID, UserName: s.Account, Type: t, Origin: s.Source, Created: s.Created}
}

// Open implements auth.SessionStore.
func (s Sessions) Open(ctx context.Context, acc auth.Account) (auth.Session, string, error) {
	sess, token, err := s.Table.Open(session.Login{
		Account: identity.Account{Name: acc.UserName, Gen: acc.Generation},
		Kind:    session.Redfish,
		Source:  auth.SourceFrom(ctx),
	})
	if err != nil {
		return auth.Session{}, "", auth.InvalidLogin()
	}
	return exported(sess), token, nil
}

// Authenticate implements auth.SessionStore.
func (s Sessions) Authenticate(_ context.Context, token string) (auth.Session, auth.Account, bool) {
	sess, acc, ok := s.Table.Authenticate(token, session.Redfish)
	return exported(sess), account(acc), ok
}

// Get implements auth.SessionStore.
func (s Sessions) Get(id string) (auth.Session, bool) {
	sess, ok := s.Table.Get(id)
	return exported(sess), ok
}

// List implements auth.SessionStore.
func (s Sessions) List() []auth.Session {
	list := s.Table.List()
	out := make([]auth.Session, len(list))
	for i, sess := range list {
		out[i] = exported(sess)
	}
	return out
}

// End implements auth.SessionStore.
func (s Sessions) End(ctx context.Context, id string) bool { return s.Table.End(id, actor(ctx)) }

// KeepThrough implements auth.SessionStore. The table learns from the change
// itself which session made it.
func (s Sessions) KeepThrough(_ context.Context, _ auth.Principal, change func() (before, after auth.Account, err error)) error {
	_, _, err := change()
	return err
}
