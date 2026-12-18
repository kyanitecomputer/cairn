// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	stdnet "net"
	"strings"
	"sync"
	"time"

	"src.kyanite.computer/dmtf/ncsi"
	"src.kyanite.computer/dmtf/ncsi/rbt"
)

// sidebandQueue is how many control frames wait for the manager. The NC sends
// one response per command and a few AENs, so a handful is plenty.
const sidebandQueue = 8

// Sideband runs the NC-SI manager on a MAC that is wired to the sideband of
// the host's NIC, and presents the NIC's LAN link as a [LinkSource]: the
// shared port is up when the NC-SI channel is enabled and its link is up.
//
// The MAC's frame runner hands the control frames it receives to [Sideband.Deliver].
type Sideband struct {
	cfg  ncsi.Config
	mgr  *ncsi.Manager
	mac  [6]byte
	send func(frame []byte) error
	rx   chan []byte
	rst  chan struct{}

	mu      sync.Mutex
	st      LinkState
	status  ncsi.Status
	chans   []ncsi.ChannelInfo
	sendErr string
	changed chan struct{}
}

// NewSideband returns a sideband for the manager configuration cfg, which sends
// frames with send.
func NewSideband(cfg ncsi.Config, send func(frame []byte) error) (*Sideband, error) {
	mgr, err := ncsi.NewManager(cfg)
	if err != nil {
		return nil, err
	}
	return &Sideband{
		cfg: cfg, mgr: mgr, mac: cfg.MAC, send: send,
		rx:      make(chan []byte, sidebandQueue),
		rst:     make(chan struct{}, 1),
		changed: make(chan struct{}, 1),
	}, nil
}

// Deliver queues an NC-SI control frame for the manager, copying it. It never
// blocks: a frame is dropped when the queue is full, which the manager's
// retries make up for.
func (s *Sideband) Deliver(frame []byte) {
	select {
	case s.rx <- append([]byte(nil), frame...):
	default:
	}
}

// Rescan makes the manager forget what it found and probe the NIC again, for
// the console. It returns at once.
func (s *Sideband) Rescan() {
	select {
	case s.rst <- struct{}{}:
	default:
	}
}

// State returns the LAN link of the NIC behind the sideband.
func (s *Sideband) State() LinkState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st
}

// Changes returns a channel that receives after a change of the link.
func (s *Sideband) Changes() <-chan struct{} { return s.changed }

// SidebandStatus is a snapshot of the NC-SI manager for the console.
type SidebandStatus struct {
	ncsi.Status
	// Channels are the channels the last probe found.
	Channels []ncsi.ChannelInfo
	// SendErr is the last failure to send a frame, until the next success.
	SendErr string
	// Config is the manager's configuration.
	Config ncsi.Config
}

// Status returns a snapshot of the manager.
func (s *Sideband) Status() SidebandStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SidebandStatus{Status: s.status, Channels: append([]ncsi.ChannelInfo(nil), s.chans...), SendErr: s.sendErr, Config: s.cfg}
}

// Run drives the manager until ctx ends: it sends the commands that come due,
// feeds it the control frames that arrive and follows its deadlines.
func (s *Sideband) Run(ctx context.Context) error {
	buf := make([]byte, ncsi.HeaderSize+ncsi.MaxPayload+ncsi.ChecksumSize)
	timer := time.NewTimer(0)
	defer timer.Stop()
	var logged uint64
	for {
		s.pump(buf)
		logged = s.publish(logged)
		wait := max(time.Until(s.mgr.Deadline()), 0)
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case frame := <-s.rx:
			s.receive(frame)
		case <-s.rst:
			s.mgr.Reset()
		case <-timer.C:
		}
	}
}

// pump sends every command the manager has due.
func (s *Sideband) pump(buf []byte) {
	var frame []byte
	for {
		pkt, err := s.mgr.Poll(time.Now(), buf)
		if err != nil || pkt == nil {
			if err != nil {
				slog.Warn("ncsi: command not built", "err", err)
			}
			return
		}
		frame = rbt.AppendFrame(frame[:0], s.mac, pkt)
		err = s.send(frame)
		s.noteSend(err)
	}
}

func (s *Sideband) noteSend(err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	s.mu.Lock()
	changed := msg != s.sendErr
	s.sendErr = msg
	s.mu.Unlock()
	if changed && err != nil {
		slog.Warn("ncsi: frame not sent", "err", err)
	}
}

func (s *Sideband) receive(frame []byte) {
	pkt, _, err := rbt.Parse(frame)
	if err != nil {
		return
	}
	if err := s.mgr.Receive(time.Now(), pkt); err != nil && !errors.Is(err, ncsi.ErrUnexpected) {
		slog.Debug("ncsi: damaged control packet", "err", err)
	}
}

// publish copies the manager's state for readers, logs what changed since
// the status numbered logged, and returns the number it saw.
func (s *Sideband) publish(logged uint64) uint64 {
	st := s.mgr.Status()
	up := st.State == ncsi.StateActive && st.HaveLink && st.Link.Up()
	var chans []ncsi.ChannelInfo
	for ci := range s.mgr.Channels() {
		chans = append(chans, ci)
	}

	s.mu.Lock()
	was := s.st
	s.status, s.chans = st, chans
	s.st.PHYFound = st.HaveChannel
	s.st.Err = ""
	if st.Err != nil {
		s.st.Err = st.Err.Error()
	}
	if up != s.st.Up {
		s.st.Changes++
		s.st.Since = time.Now()
		if up {
			s.st.UpCount++
		}
	}
	s.st.Up = up
	s.st.Link = Link{}
	if up {
		s.st.Link = Link{SpeedMbps: st.Link.Speed(), FullDuplex: st.Link.FullDuplex()}
	}
	changed := s.st != was
	s.mu.Unlock()

	if st.Seq != logged {
		logSideband(st)
	}
	if changed {
		select {
		case s.changed <- struct{}{}:
		default:
		}
	}
	return st.Seq
}

func logSideband(st ncsi.Status) {
	attrs := []any{"state", st.State.String()}
	if st.HaveChannel {
		attrs = append(attrs, "package", st.Package, "channel", st.Channel)
	}
	if st.HaveLink {
		attrs = append(attrs, "link_up", st.Link.Up(), "speed_mbps", st.Link.Speed(), "full_duplex", st.Link.FullDuplex(),
			"host_driver", st.Link.HostDriver())
	}
	if st.Err != nil {
		attrs = append(attrs, "err", st.Err.Error())
	}
	slog.Info("ncsi", attrs...)
}

// FormatChannel summarizes a channel's identity for the console.
func FormatChannel(ci ncsi.ChannelInfo) string {
	var out string
	if ci.HaveVersion {
		v := ci.Version
		out = fmt.Sprintf("NC-SI %s, firmware %q %s, PCI %04x:%04x, IANA %d", v.SpecVersion(), v.Name(), v.FirmwareString(),
			v.PCIVendorID, v.PCIDeviceID, v.ManufacturerID)
	}
	return out
}

// Format renders the manager for the console.
func (st SidebandStatus) Format() string {
	var b strings.Builder
	fmt.Fprintf(&b, "State:     %s", st.State)
	if st.HaveChannel {
		fmt.Fprintf(&b, ", package %d channel %d", st.Package, st.Channel)
	}
	b.WriteString("\n")
	if st.Err != nil {
		fmt.Fprintf(&b, "Error:     %v\n", st.Err)
	}
	if st.SendErr != "" {
		fmt.Fprintf(&b, "Send:      %s\n", st.SendErr)
	}
	if st.HaveLink {
		driver := "not running"
		if st.Link.HostDriver() {
			driver = "running"
		}
		fmt.Fprintf(&b, "Link:      %s; host NIC driver %s\n", formatNCSILink(st.Link), driver)
	}
	for _, ci := range st.Channels {
		formatChannel(&b, ci)
	}
	if st.State == ncsi.StateActive || st.State == ncsi.StateConfiguring {
		fmt.Fprintf(&b, "Filters:   unicast %s, broadcast %s, multicast %s\n", stdnet.HardwareAddr(st.Config.MAC[:]),
			formatFilter(uint32(st.Config.Broadcast), broadcastNames), formatFilter(uint32(st.Config.Multicast), multicastNames))
	}
	s := st.Stats
	fmt.Fprintf(&b, "AENs:      link %d, configuration required %d, host driver %d, other %d, ignored %d\n",
		s.AENLinkChange, s.AENConfigRequired, s.AENHostDriver, s.AENOther, s.AENIgnored)
	fmt.Fprintf(&b, "Commands:  %d sent, %d answered, %d retries, %d timeouts, %d refused, %d damaged, %d unexpected\n",
		s.Commands, s.Responses, s.Retries, s.Timeouts, s.Rejected, s.Malformed, s.Unexpected)
	fmt.Fprintf(&b, "Probes:    %d, failures %d\n", s.Probes, s.Failures)
	return b.String()
}

func formatNCSILink(l ncsi.LinkStatus) string {
	if !l.Up() {
		return "down"
	}
	duplex := "half"
	if l.FullDuplex() {
		duplex = "full"
	}
	if l.Speed() == 0 {
		return "up, speed not resolved"
	}
	return fmt.Sprintf("up, %d Mbit/s %s duplex", l.Speed(), duplex)
}

func formatChannel(b *strings.Builder, ci ncsi.ChannelInfo) {
	mark := ""
	if ci.Active {
		mark = " (in use)"
	}
	fmt.Fprintf(b, "Channel:   package %d channel %d%s", ci.Package, ci.Channel, mark)
	if ci.HaveLink {
		fmt.Fprintf(b, ", %s", formatNCSILink(ci.Link))
	}
	b.WriteString("\n")
	if ci.HaveVersion {
		fmt.Fprintf(b, "NIC:       %s\n", FormatChannel(ci))
	}
	if ci.HaveCaps {
		c := ci.Caps
		fmt.Fprintf(b, "Offers:    %d unicast, %d multicast, %d mixed MAC filters, %d VLAN filters, %d channels; global multicast filter %t; buffer %d bytes\n",
			c.Unicast, c.MulticastN, c.Mixed, c.VLANFilter, c.Channels, c.Flags&ncsi.CapAllMulticast != 0, c.Buffering)
		fmt.Fprintf(b, "           broadcast filters %s; multicast filters %s; AENs %s; host driver status %t\n",
			formatFilter(uint32(c.Broadcast), broadcastNames), formatFilter(uint32(c.Multicast), multicastNames),
			formatFilter(uint32(c.AEN), aenNames), c.Flags&ncsi.CapHostDriverStatus != 0)
	}
}

var (
	broadcastNames = []string{"ARP", "DHCP client", "DHCP server", "NetBIOS"}
	multicastNames = []string{"IPv6 NA", "IPv6 RA", "DHCPv6 relay", "DHCPv6 clients", "MLD", "IPv6 NS", "LLDP", "mDNSv4", "mDNSv6"}
	aenNames       = []string{"link status", "configuration required", "host driver status"}
)

// formatFilter lists the names of the bits set in v, "none" for no bit.
func formatFilter(v uint32, names []string) string {
	var out []string
	for i, n := range names {
		if v&(1<<i) != 0 {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return "none"
	}
	return strings.Join(out, "+")
}
