// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package console

import (
	"slices"
	"strings"

	"src.kyanite.computer/core/console"

	mjnet "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/net"
)

// The commands below exist only in an image built with the lab tag: the
// diagnostics of the silicon test campaigns, which a production image does not
// carry. The files that add them register in init, so that no production file
// names them.

// labCommands build the top-level commands of the lab build.
var labCommands []func(Options) console.Command

// labCmds returns the lab's top-level commands, none in a production build.
func labCmds(opt Options) []console.Command {
	cmds := make([]console.Command, len(labCommands))
	for i, build := range labCommands {
		cmds[i] = build(opt)
	}
	return cmds
}

// labNetSub is a net subcommand of the lab build.
type labNetSub struct {
	run      func(*mjnet.Net, []string) (string, error)
	usage    string
	help     string
	complete []string
}

// labNet holds the net subcommands of the lab build by name.
var labNet = map[string]labNetSub{}

// labNetList returns the names of the lab's net subcommands, sorted.
func labNetList() []string {
	names := make([]string, 0, len(labNet))
	for name := range labNet {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// labNetNames is the list for the help line, each name after a bar.
func labNetNames() string {
	var b strings.Builder
	for _, name := range labNetList() {
		b.WriteString("|" + name)
	}
	return b.String()
}

// labNetUsage is the usage of the lab's net subcommands, each after a bar.
func labNetUsage() string {
	var b strings.Builder
	for _, name := range labNetList() {
		b.WriteString("|" + labNet[name].usage)
	}
	return b.String()
}

// labNetHelp is the sentence the help line adds for the lab's subcommands.
func labNetHelp() string {
	var b strings.Builder
	for _, name := range labNetList() {
		b.WriteString("; " + labNet[name].help)
	}
	return b.String()
}
