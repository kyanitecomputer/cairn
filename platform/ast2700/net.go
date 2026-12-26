// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2700

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync/atomic"
	"time"
	"unsafe"

	soc "github.com/usbarmory/tamago/soc/aspeed/ast2700"

	"src.kyanite.computer/aspeed-go/hal/an8801r"
	"src.kyanite.computer/aspeed-go/hal/ast2700net"
	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/aspeed-go/hal/mdio"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/core/netstack"
	"src.kyanite.computer/core/operator"
	"src.kyanite.computer/core/telemetry/keys"
)

const (
	// cacheLine is the size of a data cache line of the Cortex-A35.
	cacheLine = 64
	// linkTime is how long the port may take to find a link at the start.
	linkTime = 10 * time.Second
)

// macDMA has room to start the DMA memory on a cache line: the linker aligns
// less, and writing back a line shared with another variable would overwrite
// what the MAC stored there.
var macDMA [ftgmac100.DMABytes + cacheLine - 1]byte

// Network returns the port on MAC0, in RGMII mode with an AN8801R as its PHY.
// It gets its address by DHCP.
func (*SoC) Network() cairn.Network { return network{} }

type network struct{}

// Start implements [cairn.Network].
func (network) Start(cfg cairn.NetworkConfig) (cairn.Link, error) {
	nic, err := startMAC(cfg.MAC)
	if err != nil {
		return nil, err
	}
	stack, err := netstack.New(netstack.Config{Hostname: cfg.Hostname, MAC: cfg.MAC})
	if err != nil {
		return nil, err
	}
	net.SocketFunc = stack.Socket
	return &link{nic: nic, stack: stack}, nil
}

// startMAC starts the PHY, waits for the link and starts the MAC. The BootMCU
// has set the clocks and delays of the MAC.
func startMAC(mac [6]byte) (*ftgmac100.Device, error) {
	ast2700net.EnableMAC0RGMII()
	phy := &an8801r.Device{MDIO: &mdio.Bus{Base: mdio.AST2700MDIO0}}
	if err := phy.InitRGMIIID(); err != nil {
		return nil, fmt.Errorf("ast2700: PHY: %w", err)
	}
	if err := phy.InitLEDs(); err != nil {
		return nil, fmt.Errorf("ast2700: LEDs of the PHY: %w", err)
	}
	l, err := phy.WaitLink(linkTime)
	if err != nil {
		return nil, fmt.Errorf("ast2700: no link: %w", err)
	}
	if err := phy.ApplyLinkSpeed(l); err != nil {
		return nil, fmt.Errorf("ast2700: speed of the PHY: %w", err)
	}
	slog.Info("link up", slog.String(keys.Component, "net"), "mbps", l.SpeedMbps, "full_duplex", l.FullDuplex)

	dev := &ftgmac100.Device{
		Base: ftgmac100.AST2700MAC0,
		MAC:  mac,
		Link: ftgmac100.Link{SpeedMbps: l.SpeedMbps, FullDuplex: l.FullDuplex},
		DMA:  ftgmac100.DMAOps{Clean: clean, Invalidate: invalidate},
	}
	addr := uint64(uintptr(unsafe.Pointer(&macDMA[0])))
	pad := -addr % cacheLine
	if err := dev.Init(addr+pad, macDMA[pad:]); err != nil {
		return nil, fmt.Errorf("ast2700: MAC: %w", err)
	}
	return dev, nil
}

// clean writes the cache lines of a buffer back before a device reads it.
func clean(addr, size uintptr) { soc.ARM.CleanDataCache(uint(addr), int(size)) }

// invalidate drops the cache lines of a buffer before the CPU reads what a
// device wrote. It cleans first, to keep the data that shares a line with the
// buffer. The CPU must not write the buffer while the device has it.
func invalidate(addr, size uintptr) {
	soc.ARM.CleanDataCache(uint(addr), int(size))
	soc.ARM.InvalidateDataCache(uint(addr), int(size))
}

// link is the port once it runs.
type link struct {
	nic   *ftgmac100.Device
	stack *netstack.Stack
	lease atomic.Pointer[netstack.Lease] // nil without one
}

// Services implements [cairn.Services]. The MAC is polled for frames.
func (l *link) Services() []operator.Service {
	return []operator.Service{
		operator.PermanentFunc("net", func(ctx context.Context) error { return l.stack.Run(ctx, l.nic) }),
		operator.PermanentFunc("dhcp", func(ctx context.Context) error { return l.stack.DHCP(ctx, l.leased) }),
	}
}

// leased keeps the lease and logs what happens to it.
func (l *link) leased(ev netstack.LeaseEvent) {
	attrs := []any{slog.String(keys.Component, "net"), "addr", netip.PrefixFrom(ev.Lease.Addr, ev.Lease.SubnetBits)}
	switch ev.Change {
	case netstack.LeaseAcquired, netstack.LeaseRenewed:
		lease := ev.Lease
		l.lease.Store(&lease)
		slog.Info("DHCP lease", append(attrs, "gateway", lease.Gateway, "server", lease.Server, "time", lease.Time)...)
	case netstack.LeaseLost:
		l.lease.Store(nil)
		slog.Error("DHCP lease lost, asking for a new one", append(attrs, "err", ev.Err)...)
	case netstack.LeaseFailed:
		slog.Warn("no DHCP lease yet", slog.String(keys.Component, "net"), "err", ev.Err)
	}
}

// WaitReady implements [cairn.Link].
func (l *link) WaitReady(ctx context.Context) netip.Addr { return l.stack.WaitReady(ctx) }

// Interfaces implements [cairn.Link]. Nothing watches the link after the start.
func (l *link) Interfaces() []redfishbmc.Interface {
	i := redfishbmc.Interface{
		ID: "eth0", MAC: l.nic.MAC,
		Up: true, SpeedMbps: l.nic.Link.SpeedMbps, FullDuplex: l.nic.Link.FullDuplex,
		DHCP: true, Origin: redfishbmc.OriginNone,
	}
	if lease := l.lease.Load(); lease != nil {
		i.Address, i.Gateway, i.Origin = netip.PrefixFrom(lease.Addr, lease.SubnetBits), lease.Gateway, redfishbmc.OriginDHCP
	}
	return []redfishbmc.Interface{i}
}
