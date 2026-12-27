//go:build tamago

package net

import (
	"errors"
	"fmt"
	stdnet "net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"src.kyanite.computer/cairn/pkg/bmccmd"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/core/console"
)

// Interfaces describes the management port to Redfish.
func (n *Net) Interfaces() []redfishbmc.Interface {
	return []redfishbmc.Interface{n.Status().Interface("eth0")}
}

// Sections returns the topics for the show command.
func (n *Net) Sections() []bmccmd.Section {
	return []bmccmd.Section{{Name: "net", Help: "management ports", Text: func() string { return n.Status().Format() }}}
}

// Commands returns the commands for the console.
func (n *Net) Commands() []console.Command {
	cmds := []console.Command{n.netCommand()}
	if n.side != nil {
		cmds = append(cmds, n.ncsiCommand())
	}
	return cmds
}

const (
	pingCount   = 3
	pingTimeout = 2 * time.Second
	arpTimeout  = 2 * time.Second
)

const netUsage = "usage: net [status|scan|ping <ip>|arp <ip>|phy <addr> <reg> [value]]"

// netCommand implements net: status of the management port and bring-up tools for
// its PHY and link.
func (n *Net) netCommand() console.Command {
	return console.Command{
		Name: "net",
		Help: "net [status|scan|ping|arp|phy] — management port (" + n.cfg.Hardware.Dedicated.Name + ")",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"status", "scan", "ping", "arp", "phy"}
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			if len(args) == 0 {
				return n.Status().Format(), nil
			}
			switch args[0] {
			case "status":
				return n.Status().Format(), nil
			case "scan":
				return netScan(n)
			case "ping":
				return netPing(n, args[1:])
			case "arp":
				return netARP(n, args[1:])
			case "phy":
				return netPHY(n, args[1:])
			}
			return netUsage, nil
		},
	}
}

func netScan(n *Net) (string, error) {
	found, err := n.Scan()
	var b strings.Builder
	for _, e := range found {
		fmt.Fprintf(&b, "MDIO address %2d: id %08x\n", e.Addr, e.ID)
	}
	if len(found) == 0 {
		b.WriteString("no PHY answers on MDIO addresses 0-31\n")
	}
	return b.String(), err
}

func parseAddr(args []string) (netip.Addr, error) {
	if len(args) != 1 {
		return netip.Addr{}, errors.New(netUsage)
	}
	addr, err := netip.ParseAddr(args[0])
	if err != nil || !addr.Is4() {
		return netip.Addr{}, fmt.Errorf("%q is not an IPv4 address", args[0])
	}
	return addr, nil
}

func netPing(n *Net, args []string) (string, error) {
	addr, err := parseAddr(args)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	lost := 0
	for range pingCount {
		rtt, err := n.Ping(addr, pingTimeout)
		if err != nil {
			lost++
			fmt.Fprintf(&b, "%v\n", err)
			continue
		}
		fmt.Fprintf(&b, "reply from %s: time=%s\n", addr, rtt.Round(10*time.Microsecond))
	}
	fmt.Fprintf(&b, "%d sent, %d received", pingCount, pingCount-lost)
	return b.String(), nil
}

func netARP(n *Net, args []string) (string, error) {
	addr, err := parseAddr(args)
	if err != nil {
		return "", err
	}
	mac, err := n.Resolve(addr, arpTimeout)
	if err != nil {
		return "", fmt.Errorf("no ARP reply for %s: %w", addr, err)
	}
	return fmt.Sprintf("%s is at %s", addr, stdnet.HardwareAddr(mac[:])), nil
}

// netPHY reads or writes a Clause 22 register of a PHY, in hex.
func netPHY(n *Net, args []string) (string, error) {
	if len(args) < 2 || len(args) > 3 {
		return "usage: net phy <addr> <reg> [value]  (hex, addr 0-31, reg 0-31)", nil
	}
	vals := make([]uint64, len(args))
	for i, a := range args {
		v, err := strconv.ParseUint(strings.TrimPrefix(a, "0x"), 16, 16)
		if err != nil {
			return "", fmt.Errorf("invalid hex %q", a)
		}
		vals[i] = v
	}
	if vals[0] > 31 || vals[1] > 31 {
		return "address and register must be 0-31", nil
	}
	addr, reg := uint8(vals[0]), uint16(vals[1])
	if len(args) == 3 {
		if err := n.PHYWrite(addr, reg, uint16(vals[2])); err != nil {
			return "", err
		}
	}
	v, err := n.PHYRead(addr, reg)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("phy %d reg %02x = %04x", addr, reg, v), nil
}

const ncsiUsage = "usage: ncsi [status|rescan]"

// ncsiCommand implements ncsi: what the NC-SI manager found and what
// it does.
func (n *Net) ncsiCommand() console.Command {
	return console.Command{
		Name: "ncsi",
		Help: "ncsi [status|rescan] — NC-SI sideband to the host NIC (" + n.cfg.Hardware.Shared.Name + "): package, channel, link, NIC version and capabilities, filters, AENs",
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

func ncsiRun(n *Net, args []string) string {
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
