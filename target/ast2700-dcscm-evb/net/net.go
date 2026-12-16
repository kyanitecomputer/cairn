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
	stdnet "net"
	"net/netip"

	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/core/netstack"
	"src.kyanite.computer/core/operator"
	"src.kyanite.computer/core/service"
)

var (
	nic   *ftgmac100.Device
	stack *netstack.Stack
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
// runner, which the FTGMAC needs polled, and DHCP, which ends when the stack
// has an address.
func Services() []operator.Service {
	return []operator.Service{
		operator.PermanentFunc("net", func(ctx context.Context) error {
			return stack.Run(ctx, nic)
		}),
		operator.Transient(service.New("dhcp", func(ctx context.Context) error {
			lease, err := stack.DHCP(ctx)
			if err != nil {
				return err
			}
			fmt.Printf("Network: DHCP IP=%s/%d gateway=%s\n", lease.Addr, lease.SubnetBits, lease.Gateway)
			return nil
		})),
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
