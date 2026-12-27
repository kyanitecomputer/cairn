// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package net

import (
	"context"
	"fmt"
	stdnet "net"
	"net/netip"
	"time"

	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/aspeed-go/hal/rtl8211e"
	"src.kyanite.computer/core/netstack"
	"src.kyanite.computer/core/operator"
)

// Net is the network of the management ports: the dedicated one, which never has
// a link if the board has none, and the shared one behind the NIC of the host.
type Net struct {
	cfg   Config
	nic   *nic
	bus   *phyBus
	stack *netstack.Stack
	link  *Linker
	addr  *Addresser
	sel   *Selector
	mux   *mux

	// nic1 and side are the shared port, nil without the sideband.
	nic1 *nic
	side *Sideband

	pinger *Pinger

	// start and startShared each belong to the service of their port.
	start, startShared macStart
}

// hasDedicated reports whether there is a port with a PHY.
func (h Hardware) hasDedicated() bool { return h.Dedicated.Base != 0 }

// idleLink is the link of a port that is not there: never up, never changing.
type idleLink struct{}

func (idleLink) State() LinkState         { return LinkState{} }
func (idleLink) Changes() <-chan struct{} { return nil }

// Start prepares the network stack, which moves no frames until the operator
// runs the [Net.Services]. It installs the stack as the socket provider of the
// Go runtime. The MACs stay in reset until their services start them, and
// idle until their links come up.
func Start(cfg Config) (*Net, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	stack, err := netstack.New(netstack.Config{
		Hostname: cfg.Hostname, MAC: cfg.MAC, DHCPWait: cfg.DHCPWait, DHCPRetry: cfg.DHCPRetry,
	})
	if err != nil {
		return nil, err
	}

	hw, ring := cfg.Hardware, ftgmac100.DMABytes
	n := &Net{
		cfg:   cfg,
		nic:   newNIC(hw, hw.Dedicated, cfg.dedicatedMAC(), cfg.DMA[:ring]),
		bus:   &phyBus{bus: hw.MDIO},
		stack: stack,
	}
	n.link = NewLinker(cfg, n.bus.finder(cfg), n.nic)
	n.start = macStart{port: hw.Dedicated, note: n.link.note, retryMin: cfg.RetryMin, retryMax: cfg.RetryMax}
	var shared LinkSource = idleLink{}
	nics := []*nic{n.nic}
	devs := []frameDev{n.nic}
	if cfg.Sideband {
		n.nic1 = newNIC(hw, hw.Shared, cfg.NCSI.MAC, cfg.DMA[ring:2*ring])
		if n.side, err = NewSideband(cfg.NCSI, n.nic1.SendOffsetEthFrame); err != nil {
			return nil, err
		}
		n.nic1.SetControl(n.side.Deliver)
		n.startShared = macStart{
			port:     hw.Shared,
			begin:    func() error { return n.nic1.SetLink(Link{SpeedMbps: 100, FullDuplex: true}) },
			note:     func(err error) { n.side.note("ncsi: sideband not started", err) },
			retryMin: cfg.RetryMin,
			retryMax: cfg.RetryMax,
		}
		shared, nics, devs = n.side, append(nics, n.nic1), append(devs, n.nic1)
	}
	n.sel = NewSelector(cfg.Mode, n.link, shared)
	n.mux = newMux(cfg.MAC, n.sel, devs)
	n.addr = NewAddresser(cfg, stack, n.sel)
	n.pinger = &Pinger{Local: n.local, NextHop: n.nextHop, Send: n.mux.SendOffsetEthFrame}
	for _, c := range nics {
		c.SetTap(n.pinger.Observe)
	}
	stdnet.SocketFunc = stack.Socket
	return n, nil
}

// Services returns the services that run the ports: the link of the dedicated
// port, the sideband of the shared one, the port selection, the frame runner,
// which the MACs need polled, and the address service with its view of the
// link.
func (n *Net) Services() []operator.Service {
	svcs := []operator.Service{
		operator.PermanentFunc("net", func(ctx context.Context) error {
			return n.stack.Run(ctx, n.mux)
		}),
		operator.PermanentFunc("addr", n.addr.Run),
		operator.PermanentFunc("addr-link", n.addr.Watch),
		operator.PermanentFunc("uplink", n.sel.Run),
	}
	if n.cfg.Hardware.hasDedicated() {
		svcs = append(svcs, operator.PermanentFunc("link", n.runLink))
	}
	if n.side != nil {
		svcs = append(svcs, operator.PermanentFunc("ncsi", n.runSideband))
	}
	return svcs
}

// runLink releases the dedicated MAC from reset, then serves the link. The reset sequence
// sleeps, which needs the interrupt service of the operator to be running.
func (n *Net) runLink(ctx context.Context) error {
	return n.start.serve(ctx, n.link.Run)
}

// runSideband releases the shared MAC from reset and starts it for the fixed link of
// the sideband, which RMII fixes at 100 Mbit/s full duplex, then serves the
// NC-SI manager.
func (n *Net) runSideband(ctx context.Context) error {
	return n.startShared.serve(ctx, n.side.Run)
}

// Status returns the state of the ports.
func (n *Net) Status() Status {
	frames, started := n.nic.Stats()
	st := newStatus(n.cfg)
	st.Active, st.Link, st.Addr = n.sel.Active(), n.link.State(), n.addr.State()
	st.Frames, st.MACRunning, st.Now = frames, started, time.Now()
	if n.side != nil {
		sh := &SharedStatus{Port: n.cfg.Hardware.Shared.Name, MAC: n.cfg.NCSI.MAC, Link: n.side.State(), Sideband: n.side.Status()}
		sh.Frames, sh.MACRunning = n.nic1.Stats()
		st.Shared = sh
	}
	return st
}

// Sideband returns the NC-SI sideband of the shared port, nil if there is
// none.
func (n *Net) Sideband() *Sideband { return n.side }

// WaitReady blocks until the stack has an address or ctx ends, and returns
// the address, the zero address after ctx ended.
func (n *Net) WaitReady(ctx context.Context) netip.Addr {
	return n.stack.WaitReady(ctx)
}

// pollBackoff paces the blocking helpers of the stack.
func pollBackoff(uint) time.Duration { return 5 * time.Millisecond }

// Ping sends an ICMP echo request and returns the round-trip time.
func (n *Net) Ping(addr netip.Addr, timeout time.Duration) (time.Duration, error) {
	return n.pinger.Ping(addr, timeout)
}

// local returns the hardware and IPv4 address of the port.
func (n *Net) local() ([6]byte, netip.Addr, bool) {
	p := n.addr.State().Prefix
	return n.cfg.MAC, p.Addr(), p.IsValid()
}

// nextHop returns the hardware address that a packet for dst goes to: dst's
// own if it is on the local network, the gateway's otherwise.
func (n *Net) nextHop(dst netip.Addr) ([6]byte, error) {
	st := n.addr.State()
	hop := dst
	if !st.Prefix.Contains(dst) {
		if !st.Gateway.IsValid() {
			return [6]byte{}, fmt.Errorf("net: %s is outside %s and there is no gateway", dst, st.Prefix)
		}
		hop = st.Gateway
	}
	mac, err := n.Resolve(hop, 2*time.Second)
	if err != nil {
		return mac, fmt.Errorf("net: no ARP reply for %s: %w", hop, err)
	}
	return mac, nil
}

// Resolve asks for the hardware address of an IPv4 address on the link with
// ARP.
func (n *Net) Resolve(addr netip.Addr, timeout time.Duration) ([6]byte, error) {
	if !n.addr.State().Prefix.IsValid() {
		return [6]byte{}, ErrNoAddress
	}
	blk := n.stack.Netstack().StackAsync().StackBlocking(pollBackoff)
	return blk.DoResolveHardwareAddress6(addr, timeout)
}

// Scan reads the identifier of every MDIO address and returns the PHYs that
// answer.
func (n *Net) Scan() ([]rtl8211e.Entry, error) {
	if !n.cfg.Hardware.hasDedicated() {
		return nil, ErrNoPHY
	}
	return rtl8211e.Scan(n.bus)
}

// PHYRead reads a register of the PHY at addr.
func (n *Net) PHYRead(addr uint8, reg uint16) (uint16, error) {
	if !n.cfg.Hardware.hasDedicated() {
		return 0, ErrNoPHY
	}
	return n.bus.Read(addr, 0, reg)
}

// PHYWrite writes a register of the PHY at addr.
func (n *Net) PHYWrite(addr uint8, reg, value uint16) error {
	if !n.cfg.Hardware.hasDedicated() {
		return ErrNoPHY
	}
	return n.bus.Write(addr, 0, reg, value)
}
