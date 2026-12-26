// Package net brings up standard Go networking on the AST2700 DC-SCM board.
//
// It connects the FTGMAC Ethernet MAC to core/netstack, which runs lneto's
// userspace TCP/IP stack and serves the stdlib's net.Listen, net.Dial and
// their UDP counterparts through TamaGo's net.SocketFunc hook. This is the
// platform-layer network bring-up that the shared management plane
// (core/mgmt) sits on top of; it is the AST2700 analog of vein's
// target/vega/net.
//
// The NIC bring-up itself lives in the build-tagged ftgmac.go.
//
// This package is only compiled for GOOS=tamago.

//go:build tamago

package net

import (
	"context"
	"fmt"
	"log/slog"
	stdnet "net"
	"net/netip"
	"sync/atomic"

	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/core/netstack"
	"src.kyanite.computer/core/operator"
)

var (
	nic   *ftgmac100.Device
	stack *netstack.Stack
	lease atomic.Pointer[netstack.Lease] // nil without one
)

// Start brings up the FTGMAC NIC, creates the lneto stack and installs
// net.SocketFunc. It returns the NIC's hardware address. The stack moves no
// frames until the operator runs the services of [Services]. The hostname is
// advertised via DHCP.
func Start(hostname string) ([6]byte, error) {
	dev, mac, err := NewNIC()
	if err != nil {
		return mac, fmt.Errorf("nic init: %w", err)
	}
	// Optional raw-frame probe (built only with the netdiag tag).
	diagnose(dev)

	s, err := netstack.New(netstack.Config{Hostname: hostname, MAC: mac})
	if err != nil {
		return mac, err
	}
	nic, stack = dev, s
	stdnet.SocketFunc = stack.Socket
	return mac, nil
}

// Services returns the services that run the network after [Start]: the frame
// runner, which the FTGMAC needs polled, and DHCP, which gets and keeps the
// address of the stack.
func Services() []operator.Service {
	return []operator.Service{
		operator.PermanentFunc("net", func(ctx context.Context) error {
			return stack.Run(ctx, nic)
		}),
		operator.PermanentFunc("dhcp", func(ctx context.Context) error {
			return stack.DHCP(ctx, logLease)
		}),
	}
}

// logLease reports the changes of the DHCP lease.
func logLease(ev netstack.LeaseEvent) {
	addr := netip.PrefixFrom(ev.Lease.Addr, ev.Lease.SubnetBits)
	switch ev.Change {
	case netstack.LeaseAcquired, netstack.LeaseRenewed:
		l := ev.Lease
		lease.Store(&l)
	case netstack.LeaseLost:
		lease.Store(nil)
	}
	switch ev.Change {
	case netstack.LeaseAcquired:
		fmt.Printf("Network: DHCP IP=%s gateway=%s\n", addr, ev.Lease.Gateway)
	case netstack.LeaseRenewed:
		slog.Info("network: DHCP lease renewed", "addr", addr, "server", ev.Lease.Server, "lease_time", ev.Lease.Time)
	case netstack.LeaseFailed:
		slog.Warn("network: DHCP attempt failed", "err", ev.Err)
	case netstack.LeaseLost:
		slog.Error("network: DHCP lease lost, asking for a new one", "addr", addr, "err", ev.Err)
	}
}

// WaitReady blocks until the stack has a routable IPv4 address (DHCP complete)
// or ctx is cancelled, returning the address (zero on cancel). Without a
// successful [Start] it waits for ctx. Network servers
// call it before listening so they bind to a real address instead of crash-
// looping against the unconfigured stack during early boot.
func WaitReady(ctx context.Context) netip.Addr {
	if stack == nil {
		<-ctx.Done()
		return netip.Addr{}
	}
	return stack.WaitReady(ctx)
}

// Interface describes the management port to Redfish.
func Interface() redfishbmc.Interface {
	i := redfishbmc.Interface{ID: "eth0", DHCP: true, Origin: redfishbmc.OriginNone}
	if nic == nil || stack == nil {
		return i
	}
	i.MAC = nic.MAC
	// NewNIC returned with a link; the driver does not watch it afterwards.
	i.Up, i.SpeedMbps, i.FullDuplex = true, nic.Link.SpeedMbps, nic.Link.FullDuplex
	if l := lease.Load(); l != nil {
		i.Address, i.Gateway, i.Origin = netip.PrefixFrom(l.Addr, l.SubnetBits), l.Gateway, redfishbmc.OriginDHCP
	}
	return i
}
