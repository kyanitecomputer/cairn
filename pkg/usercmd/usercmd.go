// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package usercmd is the console command that manages the local accounts of
// the BMC: user add|del|passwd|list.
//
// The serial console is the only way to create the first administrator, which
// is what keeps network management off until someone with physical access
// asks for it. Passwords are read without echo, never taken from the command
// line, so they stay out of the screen, the terminal log and the shell
// history.
package usercmd

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"src.kyanite.computer/core/console"
	"src.kyanite.computer/redfish/auth"
)

// Options carries what the command works on.
type Options struct {
	// Accounts is the account database.
	Accounts *auth.Accounts
	// Prompt reads a secret with the prompt, without echo; see pwprompt.
	Prompt func(prompt string) (string, error)
	// Say writes a line to the console at once, for progress that the
	// command's own output would show only when it ends. Nil drops it.
	Say func(line string)
	// Notify tells the services that depend on the accounts that they
	// changed. Nil does nothing.
	Notify func()
	// Persistent is whether the accounts survive a restart. When false,
	// the command says that they do not, as the administrator would
	// otherwise find out at the next boot.
	Persistent bool
	// Status describes what network management is doing, for list. Nil
	// leaves the line out.
	Status func() string
}

const usage = "usage: user add <name> <Administrator|Operator|ReadOnly> | user del <name> | user passwd <name> | user list"

// Command returns the console command.
func Command(opt Options) console.Command {
	if opt.Say == nil {
		opt.Say = func(string) {}
	}
	if opt.Notify == nil {
		opt.Notify = func() {}
	}
	roles := []string{auth.Administrator, auth.Operator, auth.ReadOnly}
	return console.Command{
		Name: "user",
		Help: "user add|del|passwd|list — local accounts (Administrator, Operator, ReadOnly); the first administrator turns on network management",
		Complete: func(prev []string, _ string) []string {
			switch {
			case len(prev) == 0:
				return []string{"add", "del", "passwd", "list"}
			case len(prev) == 1 && (prev[0] == "del" || prev[0] == "passwd"):
				return names(opt.Accounts)
			case len(prev) == 2 && prev[0] == "add":
				return roles
			}
			return nil
		},
		Run: func(args []string) (string, error) { return run(opt, args) },
	}
}

func names(a *auth.Accounts) []string {
	var out []string
	for _, acc := range a.List() {
		out = append(out, acc.UserName)
	}
	return out
}

func run(opt Options, args []string) (string, error) {
	if len(args) == 0 {
		return usage, nil
	}
	switch args[0] {
	case "list":
		if len(args) != 1 {
			return usage, nil
		}
		return list(opt), nil
	case "add":
		if len(args) != 3 {
			return usage, nil
		}
		role, ok := canonicalRole(args[2])
		if !ok {
			return "", fmt.Errorf("unknown role %q, want Administrator, Operator or ReadOnly", args[2])
		}
		return add(opt, args[1], role)
	case "del":
		if len(args) != 2 {
			return usage, nil
		}
		return del(opt, args[1])
	case "passwd":
		if len(args) != 2 {
			return usage, nil
		}
		return passwd(opt, args[1])
	}
	return usage, nil
}

// canonicalRole accepts a role in any letter case.
func canonicalRole(s string) (string, bool) {
	for _, r := range []string{auth.Administrator, auth.Operator, auth.ReadOnly} {
		if strings.EqualFold(s, r) {
			return r, true
		}
	}
	return "", false
}

func list(opt Options) string {
	var b strings.Builder
	accs := opt.Accounts.List()
	if len(accs) == 0 {
		b.WriteString("no accounts\n")
	} else {
		fmt.Fprintf(&b, "%-32s %-14s %s\n", "Name", "Role", "State")
		for _, acc := range accs {
			state := "enabled"
			switch {
			case !acc.Enabled:
				state = "disabled"
			case opt.Accounts.Locked(acc.UserName):
				state = "locked after failed logins"
			}
			fmt.Fprintf(&b, "%-32s %-14s %s\n", acc.UserName, acc.RoleID, state)
		}
	}
	if opt.Status != nil {
		fmt.Fprintf(&b, "Network management: %s\n", opt.Status())
	}
	if !opt.Persistent {
		b.WriteString(ramNote + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

const ramNote = "Accounts are kept in RAM only: they are lost when the BMC restarts, and network management stays off until one is created again."

// askNew reads a new password twice.
func askNew(opt Options, user string) (string, error) {
	first, err := opt.Prompt("New password for " + user + ": ")
	if err != nil {
		return "", err
	}
	second, err := opt.Prompt("Repeat the password: ")
	if err != nil {
		return "", err
	}
	if first != second {
		return "", errors.New("the passwords differ, nothing was changed")
	}
	return first, nil
}

// done is the end of a change: it tells the services, and what is not kept.
func done(opt Options, msg string) string {
	opt.Notify()
	if !opt.Persistent {
		msg += "\n" + ramNote
	}
	return msg + "\nNetwork management starts once the network has an address; user list shows its state."
}

func add(opt Options, name, role string) (string, error) {
	if _, ok := opt.Accounts.Get(name); ok {
		return "", fmt.Errorf("user %s exists; use user passwd", name)
	}
	pw, err := askNew(opt, name)
	if err != nil {
		return "", err
	}
	opt.Say("hashing the password, this takes a few seconds")
	if err := opt.Accounts.Create(name, pw, role); err != nil {
		return "", err
	}
	return done(opt, fmt.Sprintf("user %s created as %s", name, role)), nil
}

func passwd(opt Options, name string) (string, error) {
	if _, ok := opt.Accounts.Get(name); !ok {
		return "", fmt.Errorf("no user %s", name)
	}
	pw, err := askNew(opt, name)
	if err != nil {
		return "", err
	}
	opt.Say("hashing the password, this takes a few seconds")
	if err := opt.Accounts.SetPassword(name, pw); err != nil {
		return "", err
	}
	return done(opt, "password of "+name+" changed; its sessions ended"), nil
}

func del(opt Options, name string) (string, error) {
	if !slices.Contains(names(opt.Accounts), name) {
		return "", fmt.Errorf("no user %s", name)
	}
	if err := opt.Accounts.Delete(name); err != nil {
		return "", err
	}
	return done(opt, "user "+name+" deleted"), nil
}
