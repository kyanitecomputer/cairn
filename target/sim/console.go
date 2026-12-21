// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build linux

package main

import (
	"fmt"
	stdnet "net"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/console"
)

// netText renders the fake management port.
func netText(n *redfishtest.Net) string {
	var b strings.Builder
	for _, p := range n.Ports {
		state := "down"
		if p.Up {
			duplex := "half"
			if p.FullDuplex {
				duplex = "full"
			}
			state = fmt.Sprintf("up, %d Mbit/s %s duplex", p.SpeedMbps, duplex)
		}
		fmt.Fprintf(&b, "Port:      %s (simulated)\n", p.ID)
		fmt.Fprintf(&b, "Link:      %s\n", state)
		fmt.Fprintf(&b, "MAC:       %s\n", stdnet.HardwareAddr(p.MAC[:]))
		origin := "static"
		if p.Origin == redfishbmc.OriginDHCP {
			origin = "dhcp"
		}
		fmt.Fprintf(&b, "Address:   %s (%s)\n", p.Address, origin)
		if p.Gateway.IsValid() {
			fmt.Fprintf(&b, "Gateway:   %s\n", p.Gateway)
		}
		for _, d := range p.DNS {
			fmt.Fprintf(&b, "DNS:       %s\n", d)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// storeCmd reports on the RAM store, which has the scree format of the flash
// store of the board.
func storeCmd(store *cfgstore.Store) console.Command {
	return console.Command{
		Name: "store",
		Help: "store [status] — the configuration store: a scree volume in RAM, gone when the simulator exits",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"status"}
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			if len(args) > 1 || len(args) == 1 && args[0] != "status" {
				return "usage: store [status]", nil
			}
			keys, err := store.Keys()
			if err != nil {
				return "", err
			}
			st := store.Stats()
			var b strings.Builder
			b.WriteString("Backing:    RAM, a simulated NOR flash\n")
			b.WriteString("Volume:     mounted\n")
			fmt.Fprintf(&b, "Journal:    %d of %d records used, %d compactions since the format; %d erase blocks, %d free\n",
				st.JournalUsedUnits, st.JournalUnits, st.Compactions, st.TotalBlocks, st.FreeBlocks)
			fmt.Fprintf(&b, "Keys:       %d", len(keys))
			return b.String(), nil
		},
	}
}

// rawTerminal puts the terminal on f in the mode that the console shell
// expects, in which it gets every key as it is typed and echoes none. It
// returns the function that restores the terminal, or an error if f is not
// a terminal. Ctrl-C still stops the simulator.
func rawTerminal(f *os.File) (restore func(), err error) {
	fd := int(f.Fd())
	old, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return nil, err
	}
	raw := *old
	raw.Lflag &^= unix.ICANON | unix.ECHO | unix.IEXTEN
	raw.Cc[unix.VMIN], raw.Cc[unix.VTIME] = 1, 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &raw); err != nil {
		return nil, err
	}
	return func() { _ = unix.IoctlSetTermios(fd, unix.TCSETS, old) }, nil
}
