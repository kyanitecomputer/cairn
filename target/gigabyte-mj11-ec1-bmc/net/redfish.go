// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"src.kyanite.computer/cairn/pkg/redfishbmc"
)

// Interface describes the management interface as the Redfish service reports
// it: the port that carries the address, with the address of the network stack,
// which failover keeps on both ports. id is the name of the resource.
func (s Status) Interface(id string) redfishbmc.Interface {
	mac, link := s.MAC, s.Link
	if s.Shared != nil {
		mac = s.Mode.StackMAC(s.MAC, s.Shared.MAC)
		if s.Active == PortShared {
			link = s.Shared.Link
		}
	}
	i := redfishbmc.Interface{
		ID:         id,
		MAC:        mac,
		Up:         link.Up,
		SpeedMbps:  link.Link.SpeedMbps,
		FullDuplex: link.Link.FullDuplex,
		// The port always asks for a lease; the static address is the fallback.
		DHCP:     true,
		Origin:   redfishbmc.OriginNone,
		Fallback: s.Fallback,
	}
	if !s.Addr.Prefix.IsValid() {
		return i
	}
	i.Address, i.Gateway, i.DNS = s.Addr.Prefix, s.Addr.Gateway, s.Addr.DNS
	switch s.Addr.Source {
	case SourceDHCP:
		i.Origin = redfishbmc.OriginDHCP
	case SourceStatic:
		i.Origin = redfishbmc.OriginStatic
	}
	return i
}
