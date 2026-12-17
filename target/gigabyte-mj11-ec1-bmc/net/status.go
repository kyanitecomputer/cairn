// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"fmt"
	stdnet "net"
	"strings"
	"time"

	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/aspeed-go/hal/rtl8211e"
)

// Status is everything the console shows about the port.
type Status struct {
	MAC    [6]byte
	Link   LinkState
	Addr   AddrState
	Frames ftgmac100.Stats
	// MACRunning is set once the MAC has frame rings, after the first link.
	MACRunning bool
	// Now is the time the status was taken, for durations.
	Now time.Time
}

// Format renders the status for a console, one fact per line.
func (s Status) Format() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Link:      %s\n", s.linkLine())
	fmt.Fprintf(&b, "PHY:       %s\n", s.phyLine())
	fmt.Fprintf(&b, "MAC:       %s (MAC2, RGMII)\n", stdnet.HardwareAddr(s.MAC[:]))
	fmt.Fprintf(&b, "Address:   %s\n", s.addrLine())
	if s.Addr.Gateway.IsValid() {
		fmt.Fprintf(&b, "Gateway:   %s\n", s.Addr.Gateway)
	}
	if len(s.Addr.DNS) > 0 {
		dns := make([]string, len(s.Addr.DNS))
		for i, d := range s.Addr.DNS {
			dns[i] = d.String()
		}
		fmt.Fprintf(&b, "DNS:       %s\n", strings.Join(dns, ", "))
	}
	if s.Addr.Failed {
		fmt.Fprintf(&b, "DHCP:      no lease after %d attempts, still trying\n", s.Addr.Attempts)
	}
	if s.MACRunning {
		f := s.Frames
		fmt.Fprintf(&b, "TX:        %d frames, %d bytes, %d refused (ring full)\n", f.TxFrames, f.TxBytes, f.TxBusy)
		fmt.Fprintf(&b, "RX:        %d frames, %d bytes, %d bad, %d split, %d trimmed\n", f.RxFrames, f.RxBytes, f.RxErrors, f.RxSplit, f.RxTrimmed)
		if f.RxErrors > 0 || f.RxFIFOFull > 0 {
			fmt.Fprintf(&b, "RX bad:    crc %d, rx error %d, too long %d, runt %d, odd nibble %d; fifo full %d (flags overlap)\n",
				f.RxCRC, f.RxRXErr, f.RxTooLong, f.RxRunt, f.RxOddNibble, f.RxFIFOFull)
		}
	} else {
		b.WriteString("Counters:  MAC not started (no link yet)\n")
	}
	return b.String()
}

func (s Status) linkLine() string {
	l := s.Link
	if !l.Up {
		line := "down"
		if l.PHYFound {
			line += " (no carrier or negotiation running)"
		}
		if l.Err != "" {
			line += ": " + l.Err
		}
		return line
	}
	duplex := "half"
	if l.Link.FullDuplex {
		duplex = "full"
	}
	return fmt.Sprintf("up, %d Mbit/s %s duplex, for %s, %d changes",
		l.Link.SpeedMbps, duplex, s.Now.Sub(l.Since).Round(time.Second), l.Changes)
}

func (s Status) phyLine() string {
	if !s.Link.PHYFound {
		return "not found"
	}
	name := "unknown"
	if s.Link.PHY.ID == rtl8211e.PHYID {
		name = "RTL8211E"
	}
	return fmt.Sprintf("%s at MDIO address %d (id %08x)", name, s.Link.PHY.Addr, s.Link.PHY.ID)
}

func (s Status) addrLine() string {
	a := s.Addr
	if a.Source == SourceNone || !a.Prefix.IsValid() {
		return "none"
	}
	return fmt.Sprintf("%s (%s, for %s)", a.Prefix, a.Source, s.Now.Sub(a.Since).Round(time.Second))
}
