// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package net brings up the dedicated management port of the MJ11-EC1 BMC,
// MAC2 with an RTL8211E PHY over RGMII, as a set of supervised services.
//
// The link service finds the PHY, negotiates and follows the link in both
// directions: no cable, a missing PHY or a failing MDIO bus never stops the
// boot, the service retries with a growing pause. The address service asks
// for a DHCP lease whenever the link comes up and applies the configured
// static address if none arrives in time, and the frame runner moves frames
// between the MAC and core/netstack, which serves the sockets of the Go
// runtime.
//
// The state machines are plain Go with host tests; only the hardware glue
// needs GOOS=tamago.
package net

import (
	"errors"
	"fmt"
	"net/netip"
	"time"

	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
)

// Defaults of [Config].
const (
	DefaultPoll        = time.Second
	DefaultRetryFirst  = time.Second
	DefaultRetryLast   = 30 * time.Second
	DefaultDHCPWait    = 4 * time.Second
	DefaultDHCPTimeout = 30 * time.Second
	DefaultDHCPRetry   = 15 * time.Second
)

// Errors returned by [Config.Normalize].
var (
	ErrNoMAC     = errors.New("net: no MAC address")
	ErrBadMAC    = errors.New("net: MAC address is a group address")
	ErrDMASmall  = errors.New("net: DMA memory too small")
	ErrBadStatic = errors.New("net: static address is not an IPv4 prefix")
)

// Config configures the network of the management port.
type Config struct {
	// MAC is the station address of the port. It is required, and a unicast
	// address.
	MAC [6]byte

	// Hostname is announced in DHCP requests. Default "kyanite".
	Hostname string

	// DMA is the memory of the MAC's descriptor rings and buffers, which
	// the CPU must not cache, at least [ftgmac100.DMABytes] long and 16-byte
	// aligned.
	DMA []byte

	// PHYScan finds the PHY by reading the identifier of all 32 MDIO
	// addresses and taking the first RTL8211E. Otherwise PHYAddr is the
	// address. [DefaultConfig] scans: the board's address is not confirmed.
	PHYScan bool
	PHYAddr uint8

	// Poll is the interval at which the link service reads the PHY.
	// Default 1 s.
	Poll time.Duration

	// RetryMin and RetryMax bound the pause before the link service tries
	// again after it lost or could not find the PHY, which doubles from
	// the first to the second. Defaults 1 s and 30 s.
	RetryMin, RetryMax time.Duration

	// Static is the address and prefix applied when no DHCP lease arrives
	// within DHCPTimeout of the link coming up. It is an IPv4 prefix, or
	// the zero value to wait for DHCP only. DHCP goes on in the background
	// and replaces it.
	Static netip.Prefix

	// DHCPWait bounds one DHCP attempt, DHCPRetry is the pause between
	// attempts and DHCPTimeout the time after which Static applies.
	// Defaults 4 s, 15 s and 30 s.
	DHCPWait, DHCPRetry, DHCPTimeout time.Duration
}

// DefaultConfig returns a configuration that scans for the PHY and uses the
// default timing. The caller sets MAC and DMA.
func DefaultConfig() Config {
	return Config{PHYScan: true}
}

// Normalize fills unset fields with their defaults and reports whether the
// configuration is usable.
func (c *Config) Normalize() error {
	if c.MAC == [6]byte{} {
		return ErrNoMAC
	}
	if c.MAC[0]&1 != 0 {
		return fmt.Errorf("%w: %x", ErrBadMAC, c.MAC)
	}
	if len(c.DMA) < ftgmac100.DMABytes {
		return fmt.Errorf("%w: %d bytes, need %d", ErrDMASmall, len(c.DMA), ftgmac100.DMABytes)
	}
	if c.Static.IsValid() && (!c.Static.Addr().Is4() || c.Static.Bits() > 30) {
		return fmt.Errorf("%w: %s", ErrBadStatic, c.Static)
	}
	if c.Hostname == "" {
		c.Hostname = "kyanite"
	}
	for _, d := range []struct {
		field *time.Duration
		def   time.Duration
	}{
		{&c.Poll, DefaultPoll},
		{&c.RetryMin, DefaultRetryFirst},
		{&c.RetryMax, DefaultRetryLast},
		{&c.DHCPWait, DefaultDHCPWait},
		{&c.DHCPRetry, DefaultDHCPRetry},
		{&c.DHCPTimeout, DefaultDHCPTimeout},
	} {
		if *d.field <= 0 {
			*d.field = d.def
		}
	}
	c.RetryMax = max(c.RetryMax, c.RetryMin)
	return nil
}
