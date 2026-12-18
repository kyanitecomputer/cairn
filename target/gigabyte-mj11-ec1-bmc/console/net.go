// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package console

import (
	"fmt"
	stdnet "net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	tboard "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"
	"src.kyanite.computer/core/console"

	mjnet "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/net"
)

const (
	netUsage    = "usage: net [status|scan|ping <ip>|arp <ip>|phy <addr> <reg> [value]|delay [rx|tx [from [to [step [ms]]]]]]"
	pingCount   = 3
	pingTimeout = 2 * time.Second
	arpTimeout  = 2 * time.Second
)

// netText renders the status of the management port, or why there is none.
func netText(n *mjnet.Net) string {
	if n == nil {
		return "network not started"
	}
	return n.Status().Format()
}

// netCmd implements net: status of the management port and bring-up tools for
// its PHY and link.
func netCmd(n *mjnet.Net) console.Command {
	return console.Command{
		Name: "net",
		Help: "net [status|scan|ping|arp|phy|delay] — management port (MAC2); net delay sweeps the RGMII clock delay",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"status", "scan", "ping", "arp", "phy", "delay"}
			}
			if len(prev) == 1 && prev[0] == "delay" {
				return []string{"rx", "tx"}
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			if n == nil {
				return "network not started", nil
			}
			if len(args) == 0 {
				return netText(n), nil
			}
			switch args[0] {
			case "status":
				return netText(n), nil
			case "scan":
				return netScan(n)
			case "ping":
				return netPing(n, args[1:])
			case "arp":
				return netARP(n, args[1:])
			case "phy":
				return netPHY(n, args[1:])
			case "delay":
				return netDelay(n, args[1:])
			}
			return netUsage, nil
		},
	}
}

func netScan(n *mjnet.Net) (string, error) {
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
		return netip.Addr{}, fmt.Errorf("%s", netUsage)
	}
	addr, err := netip.ParseAddr(args[0])
	if err != nil || !addr.Is4() {
		return netip.Addr{}, fmt.Errorf("%q is not an IPv4 address", args[0])
	}
	return addr, nil
}

func netPing(n *mjnet.Net, args []string) (string, error) {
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

func netARP(n *mjnet.Net, args []string) (string, error) {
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
func netPHY(n *mjnet.Net, args []string) (string, error) {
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

// netDelay shows the RGMII clock delays of MAC2, or sweeps one of them. Any key
// stops a sweep; the original delay is restored in every case.
func netDelay(n *mjnet.Net, args []string) (string, error) {
	cur, err := n.Delays()
	if err != nil {
		return "", err
	}
	if len(args) == 0 {
		return fmt.Sprintf("MAC2 RGMII clock delay (SCU48): tx %s, rx %s\n"+
			"a value is six bits: bit 5 inverts the clock, bits 4:0 are the stage, 0.12 ns each (typ.)\n"+
			"usage: net delay rx|tx [from [to [step [window_ms]]]]  (default 0 63 4 1500; any key stops)",
			delayText(cur.TX), delayText(cur.RX)), nil
	}
	cfg := mjnet.SweepConfig{Which: args[0], To: 63}
	nums := make([]uint64, 0, 4)
	for _, a := range args[1:] {
		v, err := strconv.ParseUint(a, 10, 16)
		if err != nil {
			return "", fmt.Errorf("invalid number %q", a)
		}
		nums = append(nums, v)
	}
	if len(nums) > 4 {
		return netUsage, nil
	}
	for i, v := range nums {
		switch i {
		case 0:
			cfg.From = uint8(min(v, 255))
		case 1:
			cfg.To = uint8(min(v, 255))
		case 2:
			cfg.Step = uint8(min(v, 255))
		case 3:
			cfg.Window = time.Duration(v) * time.Millisecond
		}
	}
	if err := cfg.Normalize(); err != nil {
		return "", err
	}

	out := func(line string) { tboard.UART5.Write([]byte(line + "\r\n")) }
	out(fmt.Sprintf("sweeping the %s delay of MAC2 (now %s), any key stops; the original value is restored", cfg.Which, delayText(map[string]uint8{mjnet.SweepRX: cur.RX, mjnet.SweepTX: cur.TX}[cfg.Which])))
	out(mjnet.FormatSweepHeader(cfg.Which))
	abort := func() bool { _, ok := tboard.UART5.Rx(); return ok }
	rows, err := n.Sweep(cfg, abort, func(r mjnet.SweepRow) { out(mjnet.FormatSweepRow(r)) })
	now, derr := n.Delays()
	var b strings.Builder
	fmt.Fprintf(&b, "%d values tried; delay now tx %s, rx %s", len(rows), delayText(now.TX), delayText(now.RX))
	if derr != nil {
		fmt.Fprintf(&b, " (read back failed: %v)", derr)
	}
	b.WriteString("\n" + mjnet.SweepNote)
	return b.String(), err
}

func delayText(v uint8) string {
	return fmt.Sprintf("%d (invert %d, stage %d)", v, v>>5&1, v&0x1f)
}
