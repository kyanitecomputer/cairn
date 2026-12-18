// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package net

import (
	"context"
	"fmt"
	stdnet "net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/usbarmory/tamago/soc/aspeed/ast2500"

	"src.kyanite.computer/aspeed-go/hal/ast2500net"
	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/aspeed-go/hal/mdio"
	"src.kyanite.computer/aspeed-go/hal/rtl8211e"
	"src.kyanite.computer/core/netstack"
	"src.kyanite.computer/core/operator"
)

// MAC indices of the two ports.
const (
	macIndex    = 2 // the dedicated port, RGMII with the RTL8211E
	sidebandMAC = 1 // the shared port, RMII to the NC-SI sideband of the host NIC
)

// macMu serializes the reset sequences of the MACs: each unlocks the SCU, which
// the other's lock at the end of its own sequence would write-protect again
// halfway through a sequence that sleeps.
var macMu sync.Mutex

func enableMAC(index int) error {
	macMu.Lock()
	defer macMu.Unlock()
	return ast2500.EnableMAC(index)
}

// Net is the network of the management ports: the dedicated one, and the
// shared one behind the NIC of the host.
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
	arp    *ARPProbe

	enable, enableShared sync.Once
}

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
	stack, err := netstack.New(netstack.Config{Hostname: cfg.Hostname, MAC: cfg.MAC})
	if err != nil {
		return nil, err
	}

	ring := ftgmac100.DMABytes
	n := &Net{
		cfg:   cfg,
		nic:   newNIC(ftgmac100.AST2500MAC2, cfg.dedicatedMAC(), cfg.DMA[:ring]),
		bus:   &phyBus{bus: mdio.MACBus{Base: ftgmac100.AST2500MAC2}},
		stack: stack,
	}
	n.link = NewLinker(cfg, n.bus.finder(cfg), n.nic)
	var shared LinkSource = idleLink{}
	nics := []*nic{n.nic}
	devs := []frameDev{n.nic}
	if cfg.Sideband {
		n.nic1 = newNIC(ftgmac100.AST2500MAC1, cfg.NCSI.MAC, cfg.DMA[ring:2*ring])
		if n.side, err = NewSideband(cfg.NCSI, n.nic1.SendOffsetEthFrame); err != nil {
			return nil, err
		}
		n.nic1.SetControl(n.side.Deliver)
		shared, nics, devs = n.side, append(nics, n.nic1), append(devs, n.nic1)
	}
	n.sel = NewSelector(cfg.Mode, n.link, shared)
	n.mux = newMux(cfg.MAC, n.sel, devs)
	n.addr = NewAddresser(cfg, stackOps{stack}, n.sel)
	n.pinger = &Pinger{Local: n.local, NextHop: n.nextHop, Send: n.mux.SendOffsetEthFrame}
	n.arp = &ARPProbe{Local: n.local, Target: n.gateway, Send: n.mux.SendOffsetEthFrame}
	for _, c := range nics {
		c.SetTap(func(frame []byte) {
			n.pinger.Observe(frame)
			n.arp.Observe(frame)
		})
	}
	stdnet.SocketFunc = stack.Socket
	return n, nil
}

// Services returns the services that run the ports: the link of the dedicated
// port, the sideband of the shared one, the port selection, the frame runner,
// which the MACs need polled, and the address service.
func (n *Net) Services() []operator.Service {
	svcs := []operator.Service{
		operator.PermanentFunc("link", n.runLink),
		operator.PermanentFunc("net", func(ctx context.Context) error {
			return n.stack.Run(ctx, n.mux)
		}),
		operator.PermanentFunc("addr", n.addr.Run),
		operator.PermanentFunc("uplink", n.sel.Run),
	}
	if n.side != nil {
		svcs = append(svcs, operator.PermanentFunc("ncsi", n.runSideband))
	}
	return svcs
}

// runLink releases MAC2 from reset, then serves the link. The reset sequence
// sleeps, which needs the interrupt service of the operator to be running.
func (n *Net) runLink(ctx context.Context) error {
	var err error
	n.enable.Do(func() { err = enableMAC(macIndex) })
	if err != nil {
		return fmt.Errorf("net: start MAC%d: %w", macIndex, err)
	}
	return n.link.Run(ctx)
}

// runSideband releases MAC1 from reset and starts it for the fixed link of
// the sideband, which RMII fixes at 100 Mbit/s full duplex, then serves the
// NC-SI manager.
func (n *Net) runSideband(ctx context.Context) error {
	var err error
	n.enableShared.Do(func() {
		if err = enableMAC(sidebandMAC); err == nil {
			err = n.nic1.SetLink(Link{SpeedMbps: 100, FullDuplex: true})
		}
	})
	if err != nil {
		return fmt.Errorf("net: start MAC%d: %w", sidebandMAC, err)
	}
	return n.side.Run(ctx)
}

// Status returns the state of the ports.
func (n *Net) Status() Status {
	frames, started := n.nic.Stats()
	st := Status{
		Mode:       n.cfg.Mode,
		Active:     n.sel.Active(),
		MAC:        n.cfg.dedicatedMAC(),
		Link:       n.link.State(),
		Addr:       n.addr.State(),
		Frames:     frames,
		MACRunning: started,
		Now:        time.Now(),
	}
	if n.side != nil {
		sh := &SharedStatus{MAC: n.cfg.NCSI.MAC, Link: n.side.State(), Sideband: n.side.Status()}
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

// gateway returns the address the DHCP lease named as the gateway.
func (n *Net) gateway() netip.Addr { return n.addr.State().Gateway }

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
// answer. It is a bring-up tool: the board's PHY address is not confirmed.
func (n *Net) Scan() ([]rtl8211e.Entry, error) {
	return rtl8211e.Scan(n.bus)
}

// PHYRead reads a register of the PHY at addr.
func (n *Net) PHYRead(addr uint8, reg uint16) (uint16, error) {
	return n.bus.Read(addr, 0, reg)
}

// PHYWrite writes a register of the PHY at addr.
func (n *Net) PHYWrite(addr uint8, reg, value uint16) error {
	return n.bus.Write(addr, 0, reg, value)
}

// Delays returns the RGMII clock delays of MAC2.
func (n *Net) Delays() (ast2500net.Delay, error) {
	return ast2500net.Delays(macIndex)
}

// Sweep runs a sweep of the RX or TX clock delay of MAC2, see [RunSweep]. The
// original delay is back when it returns.
func (n *Net) Sweep(cfg SweepConfig, abort func() bool, emit func(SweepRow)) ([]SweepRow, error) {
	return RunSweep(cfg, n.tuner(), n.prober(), abort, emit)
}

type macTuner struct{ n *Net }

func (t macTuner) Delays() (ast2500net.Delay, error) { return t.n.Delays() }

func (t macTuner) Apply(d ast2500net.Delay) error {
	return t.n.nic.Retune(func() error { return ast2500net.SetDelays(macIndex, d) })
}

func (n *Net) tuner() Tuner { return macTuner{n} }

type macProber struct{ n *Net }

func (p macProber) Stats() ftgmac100.Stats {
	s, _ := p.n.nic.Stats()
	return s
}
func (p macProber) Probe() error                   { return p.n.arp.Probe() }
func (p macProber) Counts() (sent, replies uint64) { return p.n.arp.Counts() }
func (p macProber) LinkUp() bool                   { return p.n.link.State().Up }

func (n *Net) prober() Prober { return macProber{n} }

// stackOps adapts the network stack to [Stack].
type stackOps struct{ *netstack.Stack }

// DHCP asks for a lease and adds the DNS servers that the stack kept.
func (s stackOps) DHCP(ctx context.Context) (Lease, error) {
	lease, err := s.Stack.DHCP(ctx)
	if err != nil {
		return Lease{}, err
	}
	out := Lease{Lease: lease}
	if res, err := s.Netstack().StackAsync().ResultDHCP(); err == nil {
		out.DNS = slices.Clone(res.DNSServers)
	}
	return out, nil
}

func (s stackOps) Release() error {
	return s.Netstack().StackAsync().SetAddr4([4]byte{})
}

func (s stackOps) SetStatic(prefix netip.Prefix) error {
	addr := prefix.Addr().As4()
	as := s.Netstack().StackAsync()
	if err := as.SetAddr4(addr); err != nil {
		return err
	}
	as.SetSubnet4(addr, uint8(prefix.Bits()))
	return nil
}
