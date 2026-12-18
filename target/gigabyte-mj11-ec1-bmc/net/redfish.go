// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"net/netip"

	"src.kyanite.computer/cairn/pkg/redfishbmc"
)

// Interface describes the port as the Redfish service reports it: id is the
// name of the resource and fallback the static address that applies when DHCP
// gets no answer, invalid if there is none.
func (s Status) Interface(id string, fallback netip.Prefix) redfishbmc.Interface {
	i := redfishbmc.Interface{
		ID:         id,
		MAC:        s.MAC,
		Up:         s.Link.Up,
		SpeedMbps:  s.Link.Link.SpeedMbps,
		FullDuplex: s.Link.Link.FullDuplex,
		// The port always asks for a lease; the static address is the fallback.
		DHCP:     true,
		Origin:   redfishbmc.OriginNone,
		Fallback: fallback,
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
