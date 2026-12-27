// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package net brings up the management port of a BMC, a MAC with a PHY over
// RGMII, as a set of supervised services. A second MAC on the NC-SI sideband of
// the host's NIC can share the port of the host. A board can also have only that.
//
// The link service finds the PHY, negotiates and follows the link in both
// directions: no cable, a missing PHY or a failing MDIO bus never stops the
// boot, the service retries with a growing pause. The address service gets a
// DHCP lease whenever the link comes up, keeps it renewed and applies the
// configured static address while there is none, and the frame runner moves frames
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
	"src.kyanite.computer/aspeed-go/hal/rtl8211e"
	"src.kyanite.computer/dmtf/ncsi"
)

// Defaults of [Config].
const (
	DefaultPoll        = time.Second
	DefaultRetryFirst  = time.Second
	DefaultRetryLast   = 30 * time.Second
	DefaultDHCPWait    = 11 * time.Second
	DefaultDHCPTimeout = 30 * time.Second
	DefaultDHCPRetry   = 15 * time.Second
)

// Errors returned by [Config.Normalize].
var (
	ErrNoMAC      = errors.New("net: no MAC address")
	ErrBadMAC     = errors.New("net: MAC address is a group address")
	ErrDMASmall   = errors.New("net: DMA memory too small")
	ErrBadStatic  = errors.New("net: static address is not an IPv4 prefix")
	ErrNoSideband = errors.New("net: the shared port needs the NC-SI sideband")
	ErrBadMode    = errors.New("net: unknown management interface mode")
)

// ErrNoPHY is returned for access to the PHY of a board that has only the shared
// port.
var ErrNoPHY = errors.New("net: the board has no dedicated port")

// Port is a MAC of the chip.
type Port struct {
	// Name is what the datasheet calls it, such as MAC2.
	Name string
	// Base is the address of its registers.
	Base uint32
	// Enable takes it out of reset, with its clock running and its pins
	// connected. It may sleep, and is called again if it fails.
	Enable func() error
}

// Hardware says what the network runs on.
type Hardware struct {
	// Dedicated is the MAC of the management port, and MDIO the bus with its
	// PHY. A board that has only the shared port leaves them empty.
	Dedicated Port
	MDIO      rtl8211e.MDIOBus
	// Shared is the MAC on the NC-SI sideband, if there is one.
	Shared Port
	// Variant and DMA are for the driver of the MACs.
	Variant ftgmac100.Variant
	DMA     ftgmac100.DMAOps
}

// Config configures the network of the management port.
type Config struct {
	// Hardware is what the network runs on.
	Hardware Hardware

	// MAC is the station address of the port. It is required, and a unicast
	// address.
	MAC [6]byte

	// DedicatedMAC is the address of the dedicated port, MAC when zero. It differs from MAC
	// only in shared mode, where MAC is the shared port's.
	DedicatedMAC [6]byte

	// Mode is the port that carries the management address, default
	// [ModeDedicated]. MAC is the address of the stack in every mode: the
	// dedicated port's for dedicated and failover, where both ports use it, and
	// the shared port's for shared.
	Mode Mode

	// Sideband runs the NC-SI manager on the shared MAC, which the shared and failover
	// modes need. In dedicated mode it only inspects the host NIC, and the
	// frames of the LAN that its channel forwards are dropped.
	Sideband bool

	// SidebandMAC is the address that the shared MAC and the NC-SI channel filter for in
	// dedicated mode, where MAC is the dedicated port's. Zero derives one from
	// MAC. The other modes use MAC.
	SidebandMAC [6]byte

	// NCSI configures the manager. Its MAC is set from the mode.
	NCSI ncsi.Config

	// Hostname is announced in DHCP requests. Default "kyanite".
	Hostname string

	// DMA is the memory of the MACs' descriptor rings and buffers, which
	// the CPU must not cache, 16-byte aligned: [ftgmac100.DMABytes] for the
	// dedicated MAC and as much again for the shared one.
	DMA []byte

	// PHYScan finds the PHY by reading the identifier of all 32 MDIO
	// addresses and taking the first one that has a driver. Otherwise PHYAddr
	// is the address. [DefaultConfig] scans, so that a board need not know.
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

	// DHCPWait bounds one DHCP attempt, which sends an unanswered message
	// again after about 1, 2 and 4 s. DHCPRetry is the least time between the
	// starts of two attempts to get a lease, and Static applies once an attempt
	// failed DHCPTimeout after the link came up. Defaults 11 s, 15 s and 30 s.
	DHCPWait, DHCPRetry, DHCPTimeout time.Duration
}

// DefaultConfig returns a configuration that scans for the PHY and uses the
// default timing. The caller sets Hardware, MAC and DMA.
func DefaultConfig() Config {
	return Config{PHYScan: true, Sideband: true, NCSI: ncsi.DefaultConfig()}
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
	if need := c.dmaNeeded(); len(c.DMA) < need {
		return fmt.Errorf("%w: %d bytes, need %d", ErrDMASmall, len(c.DMA), need)
	}
	if c.Static.IsValid() && (!c.Static.Addr().Is4() || c.Static.Bits() > 30) {
		return fmt.Errorf("%w: %s", ErrBadStatic, c.Static)
	}
	if c.Hostname == "" {
		c.Hostname = "kyanite"
	}
	if c.Mode > ModeFailover {
		return fmt.Errorf("%w: %d", ErrBadMode, c.Mode)
	}
	if c.Mode != ModeDedicated && !c.Sideband {
		return fmt.Errorf("%w: mode %s", ErrNoSideband, c.Mode)
	}
	if c.Sideband {
		c.NCSI.MAC = c.sidebandMAC()
		if err := c.NCSI.Normalize(); err != nil {
			return err
		}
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

// sidebandMAC returns the address that the shared MAC and the NC-SI channel use.
func (c Config) sidebandMAC() [6]byte {
	switch {
	case c.Mode != ModeDedicated:
		return c.MAC
	case c.SidebandMAC != [6]byte{}:
		return c.SidebandMAC
	}
	mac := c.MAC
	mac[5]++
	return mac
}

// dmaNeeded returns the size of the DMA memory the ports need.
func (c Config) dmaNeeded() int {
	if c.Sideband {
		return 2 * ftgmac100.DMABytes
	}
	return ftgmac100.DMABytes
}

// dedicatedMAC returns the address of the dedicated port.
func (c Config) dedicatedMAC() [6]byte {
	if c.DedicatedMAC != [6]byte{} {
		return c.DedicatedMAC
	}
	return c.MAC
}
