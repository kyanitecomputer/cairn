// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"fmt"
	stdnet "net"
	"net/netip"
	"strings"
	"time"

	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/dmtf/ncsi"
)

// SharedStatus is the state of the shared port, a MAC behind the NIC of the
// host.
type SharedStatus struct {
	// Port is the name of the MAC, and MAC its address.
	Port string
	MAC  [6]byte
	// Link is the LAN link of the NIC, as its NC-SI channel reports it.
	Link     LinkState
	Sideband SidebandStatus
	Frames   ftgmac100.Stats
	// MACRunning is set once the MAC has frame rings.
	MACRunning bool
}

// Status is everything the console shows about the ports. The fields that
// are not Shared describe the dedicated port.
type Status struct {
	// Mode is the management interface mode, and Active the port that
	// carries the address.
	Mode   Mode
	Active int

	Shared *SharedStatus

	// Port is the name of the MAC, empty if there is no dedicated port, and
	// MAC its address.
	Port string
	MAC  [6]byte
	Link LinkState
	Addr AddrState
	// Fallback is the static address that applies when DHCP gets no answer,
	// as it was at the start. Invalid if there is none.
	Fallback netip.Prefix
	Frames   ftgmac100.Stats
	// MACRunning is set once the MAC has frame rings, after the first link.
	MACRunning bool
	// Now is the time the status was taken, for durations.
	Now time.Time
}

// newStatus returns the part of the status that the configuration decides.
func newStatus(cfg Config) Status {
	return Status{Mode: cfg.Mode, Port: cfg.Hardware.Dedicated.Name, MAC: cfg.dedicatedMAC(), Fallback: cfg.Static}
}

// Format renders the status for a console, one fact per line. The address
// comes before the ports because it is on whichever port is active, which the
// dedicated port's lines would otherwise suggest it is not.
func (s Status) Format() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Mode:      %s, the management address is on the %s port\n", s.Mode, PortName(s.Active))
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
	if s.Addr.Source == SourceDHCP {
		fmt.Fprintf(&b, "Lease:     %s\n", s.leaseLine())
	}
	if s.Addr.Failed && s.Addr.Source == SourceDHCP {
		b.WriteString("DHCP:      the lease is not renewed yet, still trying\n")
	} else if s.Addr.Failed {
		fmt.Fprintf(&b, "DHCP:      no lease after %d attempts, still trying\n", s.Addr.Attempts)
	}
	if s.Port != "" || s.Shared == nil {
		s.formatDedicated(&b)
	}
	if s.Shared != nil {
		s.Shared.format(&b, s.Now)
	}
	return b.String()
}

// formatDedicated appends the lines of the dedicated port.
func (s Status) formatDedicated(b *strings.Builder) {
	fmt.Fprintf(b, "Link:      %s\n", s.linkLine())
	fmt.Fprintf(b, "PHY:       %s\n", s.phyLine())
	fmt.Fprintf(b, "MAC:       %s (%s, RGMII)\n", stdnet.HardwareAddr(s.MAC[:]), s.Port)
	if s.MACRunning {
		f := s.Frames
		fmt.Fprintf(b, "TX:        %d frames, %d bytes, %d refused (ring full)\n", f.TxFrames, f.TxBytes, f.TxBusy)
		fmt.Fprintf(b, "RX:        %d frames, %d bytes, %d bad, %d split, %d trimmed\n", f.RxFrames, f.RxBytes, f.RxErrors, f.RxSplit, f.RxTrimmed)
		if f.RxErrors > 0 || f.RxFIFOFull > 0 {
			fmt.Fprintf(b, "RX bad:    crc %d, rx error %d, too long %d, runt %d, odd nibble %d; fifo full %d (flags overlap)\n",
				f.RxCRC, f.RxRXErr, f.RxTooLong, f.RxRunt, f.RxOddNibble, f.RxFIFOFull)
		}
	} else {
		b.WriteString("Counters:  MAC not started (no link yet)\n")
	}
}

// format appends the lines of the shared port.
func (sh *SharedStatus) format(b *strings.Builder, now time.Time) {
	fmt.Fprintf(b, "Shared:    %s\n", sh.linkLine(now))
	for _, ci := range sh.Sideband.Channels {
		if ci.Active && ci.HaveVersion {
			fmt.Fprintf(b, "NIC:       %s\n", FormatChannel(ci))
		}
	}
	fmt.Fprintf(b, "MAC:       %s (%s, RMII, NC-SI)\n", stdnet.HardwareAddr(sh.MAC[:]), sh.Port)
	if sh.MACRunning {
		f := sh.Frames
		fmt.Fprintf(b, "TX:        %d frames, %d bytes, %d refused (ring full)\n", f.TxFrames, f.TxBytes, f.TxBusy)
		fmt.Fprintf(b, "RX:        %d frames, %d bytes, %d bad, %d split, %d trimmed\n", f.RxFrames, f.RxBytes, f.RxErrors, f.RxSplit, f.RxTrimmed)
	} else {
		fmt.Fprintf(b, "Counters:  %s not started\n", sh.Port)
	}
}

func (sh *SharedStatus) linkLine(now time.Time) string {
	st := sh.Sideband.Status
	switch {
	case sh.Link.Up:
		duplex := "half"
		if sh.Link.Link.FullDuplex {
			duplex = "full"
		}
		return fmt.Sprintf("up, %d Mbit/s %s duplex on NC-SI package %d channel %d, for %s, %d changes",
			sh.Link.Link.SpeedMbps, duplex, st.Package, st.Channel, now.Sub(sh.Link.Since).Round(time.Second), sh.Link.Changes)
	case st.State == ncsi.StateActive:
		line := fmt.Sprintf("down (NC-SI package %d channel %d is enabled, the NIC port has no link)", st.Package, st.Channel)
		if sh.Link.Changes > 0 {
			line += fmt.Sprintf(", for %s, %d changes", now.Sub(sh.Link.Since).Round(time.Second), sh.Link.Changes)
		}
		return line
	}
	line := "down (NC-SI " + st.State.String()
	if st.Err != nil {
		line += ": " + st.Err.Error()
	}
	return line + ")"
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
	if d, ok := phyDrivers[s.Link.PHY.ID]; ok {
		name = d.name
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

func (s Status) leaseLine() string {
	a := s.Addr
	line := fmt.Sprintf("without end from %s", a.Server)
	if a.LeaseTime > 0 {
		line = fmt.Sprintf("%s from %s", a.LeaseTime, a.Server)
		if left := a.Leased.Add(a.LeaseTime).Sub(s.Now).Round(time.Second); left > 0 {
			line += fmt.Sprintf(", ends in %s", left)
		} else {
			line += fmt.Sprintf(", ENDED %s ago", -left)
		}
	}
	line += fmt.Sprintf(", renewed %d times", a.Renewals)
	if a.Renewals > 0 {
		line += fmt.Sprintf(", last %s ago", s.Now.Sub(a.Leased).Round(time.Second))
	}
	return line
}
