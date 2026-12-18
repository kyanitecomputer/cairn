// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package console

import (
	"src.kyanite.computer/core/console"

	mjnet "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/net"
)

const ncsiUsage = "usage: ncsi [status|rescan]"

// ncsiCmd implements ncsi: what the NC-SI manager found behind MAC1 and what
// it does.
func ncsiCmd(n *mjnet.Net) console.Command {
	return console.Command{
		Name: "ncsi",
		Help: "ncsi [status|rescan] — NC-SI sideband to the host NIC (MAC1): package, channel, link, NIC version and capabilities, filters, AENs",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"status", "rescan"}
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			return ncsiRun(n, args), nil
		},
	}
}

func ncsiRun(n *mjnet.Net, args []string) string {
	if n == nil || n.Sideband() == nil {
		return "NC-SI is not running: the network or its sideband did not start"
	}
	sb := n.Sideband()
	switch {
	case len(args) == 0 || args[0] == "status":
		return sb.Status().Format()
	case args[0] == "rescan":
		sb.Rescan()
		return "probing the NIC again"
	}
	return ncsiUsage
}
