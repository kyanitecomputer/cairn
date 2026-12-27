// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package console

import "src.kyanite.computer/core/console"

// An image built with the lab tag can break itself on purpose, so that a test
// sees whether the watchdog and the crash record work. The file with the command
// registers in init, so that no production file names it.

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
