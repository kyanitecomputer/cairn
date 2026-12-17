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

// macIndex is the MAC of the dedicated management port.
const macIndex = 2

// Net is the network of the management port.
type Net struct {
	cfg   Config
	nic   *nic
	bus   *phyBus
	stack *netstack.Stack
	link  *Linker
	addr  *Addresser

	pinger *Pinger
	arp    *ARPProbe

	enable sync.Once
}

// Start prepares the network stack, which moves no frames until the operator
// runs the [Net.Services]. It installs the stack as the socket provider of the
// Go runtime. The MAC stays in reset until the link service starts it, and
// idle until the link comes up.
func Start(cfg Config) (*Net, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	stack, err := netstack.New(netstack.Config{Hostname: cfg.Hostname, MAC: cfg.MAC})
	if err != nil {
		return nil, err
	}

	n := &Net{
		cfg:   cfg,
		nic:   newNIC(cfg.MAC, cfg.DMA),
		bus:   &phyBus{bus: mdio.MACBus{Base: ftgmac100.AST2500MAC2}},
		stack: stack,
	}
	n.link = NewLinker(cfg, n.bus.finder(cfg), n.nic)
	n.addr = NewAddresser(cfg, stackOps{stack}, n.link)
	n.pinger = &Pinger{Local: n.local, NextHop: n.nextHop, Send: n.nic.SendOffsetEthFrame}
	n.arp = &ARPProbe{Local: n.local, Target: n.gateway, Send: n.nic.SendOffsetEthFrame}
	n.nic.SetTap(func(frame []byte) {
		n.pinger.Observe(frame)
		n.arp.Observe(frame)
	})
	stdnet.SocketFunc = stack.Socket
	return n, nil
}

// Services returns the services that run the port: the link, the frame
// runner, which the MAC needs polled, and the address service.
func (n *Net) Services() []operator.Service {
	return []operator.Service{
		operator.PermanentFunc("link", n.runLink),
		operator.PermanentFunc("net", func(ctx context.Context) error {
			return n.stack.Run(ctx, n.nic)
		}),
		operator.PermanentFunc("addr", n.addr.Run),
	}
}

// runLink releases MAC2 from reset, then serves the link. The reset sequence
// sleeps, which needs the interrupt service of the operator to be running.
func (n *Net) runLink(ctx context.Context) error {
	var err error
	n.enable.Do(func() { err = ast2500.EnableMAC(macIndex) })
	if err != nil {
		return fmt.Errorf("net: start MAC%d: %w", macIndex, err)
	}
	return n.link.Run(ctx)
}

// Status returns the state of the port.
func (n *Net) Status() Status {
	frames, started := n.nic.Stats()
	return Status{
		MAC:        n.cfg.MAC,
		Link:       n.link.State(),
		Addr:       n.addr.State(),
		Frames:     frames,
		MACRunning: started,
		Now:        time.Now(),
	}
}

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

func (s stackOps) SetStatic(prefix netip.Prefix) error {
	addr := prefix.Addr().As4()
	as := s.Netstack().StackAsync()
	if err := as.SetAddr4(addr); err != nil {
		return err
	}
	as.SetSubnet4(addr, uint8(prefix.Bits()))
	return nil
}
