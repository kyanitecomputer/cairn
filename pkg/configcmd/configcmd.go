// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package configcmd is the console command that reads and changes the system
// configuration, shared by the cairn targets: set stages a change, save writes
// the staged changes to the store.
package configcmd

import (
	"fmt"
	"strings"

	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/core/console"
)

const usage = "usage: config [get [name]] | set <name> <value> | unset <name> | save | discard"

// Options configure [Command].
type Options struct {
	// Persistent tells whether the configuration is saved to flash. A
	// volatile one says so when it is saved.
	Persistent bool
	// Saved is called after a save with the names of the settings that
	// changed. It may start applying them.
	Saved func(names []string)
}

// Command returns the config command for the editor.
func Command(ed *config.Editor, opt Options) console.Command {
	return console.Command{
		Name: "config",
		Help: "config [get|set|unset|save|discard] — system configuration (" + strings.Join(config.Settings(), ", ") + "); set stages, save writes",
		Complete: func(prev []string, _ string) []string {
			switch {
			case len(prev) == 0:
				return []string{"get", "set", "unset", "save", "discard"}
			case len(prev) == 1 && (prev[0] == "get" || prev[0] == "set" || prev[0] == "unset"):
				return config.Settings()
			}
			return nil
		},
		Run: func(args []string) (string, error) { return run(ed, opt, args) },
	}
}

func run(ed *config.Editor, opt Options, args []string) (string, error) {
	if len(args) == 0 {
		args = []string{"get"}
	}
	rest := args[1:]
	switch args[0] {
	case "get", "show":
		return get(ed, rest)
	case "set":
		if len(rest) != 2 {
			return usage, nil
		}
		if err := ed.Set(rest[0], rest[1]); err != nil {
			return "", err
		}
		return "staged: " + rest[0] + " (config save writes it)", nil
	case "unset":
		if len(rest) != 1 {
			return usage, nil
		}
		if err := ed.Unset(rest[0]); err != nil {
			return "", err
		}
		return "staged: " + rest[0] + " back to its default (config save writes it)", nil
	case "discard":
		ed.Discard()
		return "staged changes dropped", nil
	case "save":
		return save(ed, opt)
	}
	return usage, nil
}

func get(ed *config.Editor, args []string) (string, error) {
	switch len(args) {
	case 0:
		var b strings.Builder
		for i, v := range ed.All() {
			if i > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(line(v))
		}
		return b.String(), nil
	case 1:
		v, err := ed.Get(args[0])
		if err != nil {
			return "", err
		}
		return line(v), nil
	}
	return usage, nil
}

func line(v config.Value) string {
	note := string(v.Source)
	if v.Removal {
		note = "pending removal, default"
	}
	return fmt.Sprintf("%-14s %-20s (%s)", v.Name, v.Value, note)
}

func save(ed *config.Editor, opt Options) (string, error) {
	pending := ed.Pending()
	if len(pending) == 0 {
		return "nothing staged", nil
	}
	saved, err := ed.Save()
	if opt.Saved != nil && len(saved) > 0 {
		opt.Saved(saved)
	}
	if err != nil {
		return "", fmt.Errorf("saved %d of %d: %w", len(saved), len(pending), err)
	}
	var b strings.Builder
	if len(saved) == 0 {
		b.WriteString("already saved, no flash written")
	} else {
		fmt.Fprintf(&b, "saved: %s", strings.Join(saved, ", "))
	}
	if !opt.Persistent {
		b.WriteString("\nthe store is volatile: these are lost at the next boot")
	}
	if opt.Persistent && len(saved) > 0 {
		b.WriteString("\nnetwork settings apply at the next boot")
	}
	return b.String(), nil
}
