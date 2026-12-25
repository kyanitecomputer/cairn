// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package usercmd_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"src.kyanite.computer/cairn/pkg/accountstore"
	"src.kyanite.computer/cairn/pkg/usercmd"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/core/passhash"
	"src.kyanite.computer/redfish/auth"
)

const pw = "correct horse battery"

type rig struct {
	accounts auth.AccountStore
	storage  *identity.Memory
	cmd      console.Command
	typed    []string // what the prompts read, in order
	prompts  []string
	said     []string
	notified int
	id       *identity.Store
}

func (r *rig) create(t *testing.T, name, password, role string) {
	t.Helper()
	req := auth.NewAccount{UserName: name, Password: password, RoleID: role}
	if err := r.accounts.CreateAccount(context.Background(), req); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) login(name, password string) error {
	_, err := r.accounts.Login(context.Background(), name, password)
	return err
}

func newRig(t *testing.T, persistent bool) *rig {
	t.Helper()
	return newRigOn(t, persistent, &identity.Memory{})
}

func newRigOn(t *testing.T, persistent bool, storage *identity.Memory) *rig {
	t.Helper()
	h, err := passhash.New(passhash.Config{Time: 1, MemoryKiB: 8})
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{storage: storage}
	cfg := identity.DefaultConfig()
	cfg.Storage, cfg.Hasher = r.storage, h
	id, err := identity.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.accounts = accountstore.New(id, func(identity.Event) {})
	r.id = id
	r.cmd = usercmd.Command(usercmd.Options{
		Accounts: r.accounts,
		Damaged:  id.Damaged,
		Remove:   id.RemoveDamaged,
		Prompt: func(p string) (string, error) {
			r.prompts = append(r.prompts, p)
			if len(r.typed) == 0 {
				return "", errors.New("canceled")
			}
			s := r.typed[0]
			r.typed = r.typed[1:]
			return s, nil
		},
		Say:        func(l string) { r.said = append(r.said, l) },
		Notify:     func() { r.notified++ },
		Persistent: persistent,
		Status:     func() string { return "waiting for an administrator account" },
	})
	return r
}

func (r *rig) run(typed []string, args ...string) (string, error) {
	r.typed = typed
	return r.cmd.Run(args)
}

func TestAddListDel(t *testing.T) {
	r := newRig(t, true)

	out, err := r.run([]string{pw, pw}, "add", "admin", "administrator")
	if err != nil || !strings.Contains(out, "user admin created as Administrator") {
		t.Fatalf("add = %q, %v", out, err)
	}
	if r.notified != 1 {
		t.Errorf("services told %d times, want 1", r.notified)
	}
	if strings.Contains(out, "RAM only") {
		t.Error("a persistent store was called RAM")
	}
	if !slices.Equal(r.prompts, []string{"New password for admin: ", "Repeat the password: "}) {
		t.Errorf("prompts: %q", r.prompts)
	}
	if len(r.said) != 1 {
		t.Errorf("progress lines: %q", r.said)
	}
	if err := r.login("admin", pw); err != nil {
		t.Errorf("the new account does not log in: %v", err)
	}

	if _, err := r.run([]string{pw, pw}, "add", "oper", "OPERATOR"); err != nil {
		t.Fatal(err)
	}
	out, _ = r.run(nil, "list")
	for _, want := range []string{"admin", "Administrator", "oper", "Operator", "enabled", "Network management: waiting"} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, pw) || strings.Contains(out, "$argon2id") {
		t.Errorf("list shows secrets:\n%s", out)
	}

	if _, err := r.run(nil, "del", "oper"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.accounts.Get("oper"); ok {
		t.Error("oper is still there")
	}
	// The last administrator stays.
	if _, err := r.run(nil, "del", "admin"); err == nil {
		t.Error("the last administrator was deleted")
	}
}

func TestRAMNote(t *testing.T) {
	r := newRig(t, false)
	out, err := r.run([]string{pw, pw}, "add", "admin", "Administrator")
	if err != nil || !strings.Contains(out, "RAM only") {
		t.Errorf("add = %q, %v: it must say the account is lost at restart", out, err)
	}
	if out, _ := r.run(nil, "list"); !strings.Contains(out, "RAM only") {
		t.Errorf("list does not say it:\n%s", out)
	}
}

func TestErrors(t *testing.T) {
	tests := []struct {
		name  string
		typed []string
		args  []string
		want  string
	}{
		{"unknown role", nil, []string{"add", "bob", "root"}, "unknown role"},
		{"passwords differ", []string{pw, pw + "x"}, []string{"add", "bob", "ReadOnly"}, "differ"},
		{"password too short", []string{"short", "short"}, []string{"add", "bob", "ReadOnly"}, "password must be"},
		{"bad name", []string{pw, pw}, []string{"add", strings.Repeat("b", 65), "ReadOnly"}, "name"},
		{"password of the name", []string{"bobbobbobbob", "bobbobbobbob"}, []string{"add", "bobbobbobbob", "ReadOnly"}, "password"},
		{"canceled", nil, []string{"add", "bob", "ReadOnly"}, "canceled"},
		{"existing user", nil, []string{"add", "admin", "ReadOnly"}, "exists"},
		{"passwd of nobody", nil, []string{"passwd", "nobody"}, "no user"},
		{"del of nobody", nil, []string{"del", "nobody"}, "no user"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, true)
			r.create(t, "admin", pw, auth.Administrator)
			before := r.notified
			_, err := r.run(tt.typed, tt.args...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want one with %q", err, tt.want)
			}
			if r.notified != before {
				t.Error("services were told about a change that failed")
			}
			if _, ok := r.accounts.Get("bob"); ok {
				t.Error("a failed add left an account")
			}
		})
	}
}

func TestPasswd(t *testing.T) {
	r := newRig(t, true)
	r.create(t, "admin", pw, auth.Administrator)
	next := "another long password"
	if _, err := r.run([]string{next, next}, "passwd", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := r.login("admin", pw); err == nil {
		t.Error("the old password still works")
	}
	if err := r.login("admin", next); err != nil {
		t.Errorf("the new password does not work: %v", err)
	}
}

func TestUsage(t *testing.T) {
	r := newRig(t, true)
	for _, args := range [][]string{nil, {"frob"}, {"add"}, {"add", "a"}, {"add", "a", "ReadOnly", "x"}, {"del"}, {"passwd"}, {"list", "x"}} {
		out, err := r.run(nil, args...)
		if err != nil || !strings.HasPrefix(out, "usage:") {
			t.Errorf("user %v = %q, %v, want the usage", args, out, err)
		}
	}
}

func TestComplete(t *testing.T) {
	r := newRig(t, true)
	r.create(t, "admin", pw, auth.Administrator)
	tests := []struct {
		prev []string
		want []string
	}{
		{nil, []string{"add", "del", "passwd", "list", "repair"}},
		{[]string{"del"}, []string{"admin"}},
		{[]string{"passwd"}, []string{"admin"}},
		{[]string{"add", "bob"}, []string{"Administrator", "Operator", "ReadOnly"}},
		{[]string{"list"}, nil},
	}
	for _, tt := range tests {
		if got := r.cmd.Complete(tt.prev, ""); !slices.Equal(got, tt.want) {
			t.Errorf("Complete(%v) = %v, want %v", tt.prev, got, tt.want)
		}
	}
}

func TestMustChange(t *testing.T) {
	r := newRig(t, true)
	r.create(t, "admin", pw, auth.Administrator)
	acc, _ := r.accounts.Get("admin")
	if acc.PasswordChangeRequired {
		t.Error("an account made on the console has to change its password")
	}
	yes := true
	if _, _, err := r.accounts.ChangeAccount(context.Background(), "admin", auth.AccountChange{PasswordChangeRequired: &yes}); err != nil {
		t.Fatal(err)
	}
	if out, _ := r.run(nil, "list"); !strings.Contains(out, "password must be changed") {
		t.Errorf("list does not say so:\n%s", out)
	}
	next := "another long password"
	if _, err := r.run([]string{next, next}, "passwd", "admin"); err != nil {
		t.Fatal(err)
	}
	if acc, _ := r.accounts.Get("admin"); acc.PasswordChangeRequired {
		t.Error("a password set on the console still has to be changed")
	}
}

func TestRepair(t *testing.T) {
	mem := &identity.Memory{}
	if err := mem.Put("acct/0123456789abcdef01234567", []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	r := newRigOn(t, true, mem)
	if out, _ := r.run(nil, "list"); !strings.Contains(out, "1 stored accounts cannot be read") {
		t.Errorf("list does not say that a record is unreadable:\n%s", out)
	}
	out, err := r.run(nil, "repair")
	if err != nil || !strings.Contains(out, "1 unreadable stored accounts deleted") {
		t.Fatalf("repair = %q, %v", out, err)
	}
	if out, _ := r.run(nil, "list"); strings.Contains(out, "cannot be read") {
		t.Errorf("list still says so:\n%s", out)
	}
	if out, err := r.run(nil, "repair"); err != nil || !strings.Contains(out, "nothing in the account store") {
		t.Errorf("repair of nothing = %q, %v", out, err)
	}
}

func TestRepairSettings(t *testing.T) {
	mem := &identity.Memory{}
	if err := mem.Put(identity.PolicyKey, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	r := newRigOn(t, true, mem)
	out, _ := r.run(nil, "list")
	if !strings.Contains(out, "settings cannot be read") || strings.Contains(out, "stored accounts") {
		t.Errorf("list must name the settings, and no accounts:\n%s", out)
	}
	out, err := r.run(nil, "repair")
	if err != nil || !strings.Contains(out, "Basic authentication disabled") || strings.Contains(out, "stored accounts") {
		t.Fatalf("repair = %q, %v", out, err)
	}
	r = newRigOn(t, true, mem)
	if out, _ := r.run(nil, "list"); strings.Contains(out, "cannot be read") {
		t.Errorf("still unreadable after a restart:\n%s", out)
	}
	if got := r.accounts.Policy().BasicAuth; got != auth.BasicDisabled {
		t.Errorf("BasicAuth = %s after the repair and a restart", got)
	}
}
