// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc

import (
	"context"
	"fmt"
	"net"
	"net/netip"

	"src.kyanite.computer/redfish/gen"
	"src.kyanite.computer/redfish/server"
)

func (p *provider) ListEthernetInterface(_ context.Context, prm server.Params) ([]string, error) {
	if prm.Get("ManagerId") != managerID {
		return []string{}, nil
	}
	out := []string{}
	for _, i := range p.cfg.Network.Interfaces() {
		out = append(out, "/redfish/v1/Managers/"+managerID+"/EthernetInterfaces/"+i.ID)
	}
	return out, nil
}

func (p *provider) GetEthernetInterface(_ context.Context, prm server.Params) (*gen.EthernetInterface, error) {
	if prm.Get("ManagerId") != managerID {
		return nil, nil
	}
	for _, i := range p.cfg.Network.Interfaces() {
		if i.ID == prm.Get("EthernetInterfaceId") {
			return ethernetInterface(i, p.cfg.Network.Hostname()), nil
		}
	}
	return nil, nil
}

func (p *provider) PatchEthernetInterface(ctx context.Context, prm server.Params, patch *gen.EthernetInterfacePatch) (*gen.EthernetInterface, error) {
	if err := readOnly(patch); err != nil {
		return nil, err
	}
	return p.GetEthernetInterface(ctx, prm)
}

// ethernetInterface renders a port. An address in use that came from a lease
// is DHCP, the fallback is listed as the static address that DHCP gives way
// to when it gets no answer.
func ethernetInterface(i Interface, host string) *gen.EthernetInterface {
	e := &gen.EthernetInterface{
		Id:               i.ID,
		Name:             "Manager Ethernet Interface",
		MACAddress:       net.HardwareAddr(i.MAC[:]).String(),
		InterfaceEnabled: new(true), // the BMC cannot switch it off
		LinkStatus:       gen.EthernetInterfaceLinkStatusLinkDown,
		Status:           healthy(),
		HostName:         host,
		// OCP Baseline requires it, and gen cannot send the null that an
		// unknown domain calls for.
		FQDN:          host,
		NameServers:   []string{},
		IPv4Addresses: []gen.IPAddressesIPv4Address{},
	}
	if i.Up {
		e.LinkStatus = gen.EthernetInterfaceLinkStatusLinkUp
		e.SpeedMbps = new(int64(i.SpeedMbps))
		e.FullDuplex = new(i.FullDuplex)
	}
	if i.Address.Addr().Is4() {
		origin := gen.IPAddressesIPv4AddressOriginStatic
		if i.Origin == OriginDHCP {
			origin = gen.IPAddressesIPv4AddressOriginDHCP
		}
		a := gen.IPAddressesIPv4Address{
			Address:       i.Address.Addr().String(),
			SubnetMask:    mask(i.Address),
			AddressOrigin: origin,
		}
		if i.Gateway.IsValid() {
			a.Gateway = i.Gateway.String()
		}
		e.IPv4Addresses = append(e.IPv4Addresses, a)
	}
	for _, d := range i.DNS {
		e.NameServers = append(e.NameServers, d.String())
	}
	e.DHCPv4 = &gen.EthernetInterfaceDHCPv4Configuration{
		DHCPEnabled:     new(i.DHCP),
		UseDNSServers:   new(i.DHCP),
		UseGateway:      new(i.DHCP),
		FallbackAddress: gen.EthernetInterfaceDHCPFallbackNone,
	}
	if i.Fallback.Addr().Is4() {
		e.DHCPv4.FallbackAddress = gen.EthernetInterfaceDHCPFallbackStatic
		e.IPv4StaticAddresses = []gen.IPAddressesIPv4Address{{
			Address:       i.Fallback.Addr().String(),
			SubnetMask:    mask(i.Fallback),
			AddressOrigin: gen.IPAddressesIPv4AddressOriginStatic,
		}}
	}
	return e
}

// mask renders the prefix length of an IPv4 prefix as a dotted subnet mask.
func mask(p netip.Prefix) string {
	m := net.CIDRMask(p.Bits(), 32)
	return fmt.Sprintf("%d.%d.%d.%d", m[0], m[1], m[2], m[3])
}
