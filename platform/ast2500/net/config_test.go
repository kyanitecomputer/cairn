// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"errors"
	"net/netip"
	"testing"
	"time"

	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/dmtf/ncsi"
)

func TestNormalize(t *testing.T) {
	mac := [6]byte{0x02, 0, 0, 0, 0, 2}
	dma := make([]byte, 2*ftgmac100.DMABytes)
	tests := []struct {
		name   string
		mutate func(*Config)
		want   error
	}{
		{"valid", func(*Config) {}, nil},
		{"no MAC", func(c *Config) { c.MAC = [6]byte{} }, ErrNoMAC},
		{"multicast MAC", func(c *Config) { c.MAC[0] = 0x03 }, ErrBadMAC},
		{"DMA too small", func(c *Config) { c.DMA = c.DMA[:100] }, ErrDMASmall},
		{"IPv6 static", func(c *Config) { c.Static = netip.MustParsePrefix("fe80::1/64") }, ErrBadStatic},
		{"host route static", func(c *Config) { c.Static = netip.MustParsePrefix("10.0.0.1/32") }, ErrBadStatic},
		{"IPv4 static", func(c *Config) { c.Static = netip.MustParsePrefix("10.0.0.1/24") }, nil},
		{"DMA too small for the sideband", func(c *Config) { c.DMA = c.DMA[:ftgmac100.DMABytes] }, ErrDMASmall},
		{"one MAC without the sideband", func(c *Config) { c.Sideband, c.DMA = false, c.DMA[:ftgmac100.DMABytes] }, nil},
		{"shared needs the sideband", func(c *Config) { c.Mode, c.Sideband = ModeShared, false }, ErrNoSideband},
		{"failover needs the sideband", func(c *Config) { c.Mode, c.Sideband = ModeFailover, false }, ErrNoSideband},
		{"shared", func(c *Config) { c.Mode = ModeShared }, nil},
		{"unknown mode", func(c *Config) { c.Mode = 7 }, ErrBadMode},
		{"NC-SI package out of range", func(c *Config) { c.NCSI.Package = 9 }, ncsi.ErrPackage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.MAC, cfg.DMA = mac, dma
			tt.mutate(&cfg)
			if err := cfg.Normalize(); !errors.Is(err, tt.want) {
				t.Fatalf("Normalize = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestNormalizeDefaults(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MAC, cfg.DMA = [6]byte{0x02, 0, 0, 0, 0, 2}, make([]byte, 2*ftgmac100.DMABytes)
	if err := cfg.Normalize(); err != nil {
		t.Fatal(err)
	}
	if !cfg.PHYScan {
		t.Error("the default configuration does not scan for the PHY")
	}
	for name, got := range map[string]time.Duration{
		"Poll": cfg.Poll, "RetryMin": cfg.RetryMin, "RetryMax": cfg.RetryMax,
		"DHCPWait": cfg.DHCPWait, "DHCPRetry": cfg.DHCPRetry, "DHCPTimeout": cfg.DHCPTimeout,
	} {
		if got <= 0 {
			t.Errorf("%s = %v, want a default", name, got)
		}
	}
	if cfg.Hostname == "" {
		t.Error("no default hostname")
	}
}

func TestNormalizeRetryMaxNotBelowMin(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MAC, cfg.DMA = [6]byte{0x02, 0, 0, 0, 0, 2}, make([]byte, 2*ftgmac100.DMABytes)
	cfg.RetryMin, cfg.RetryMax = time.Minute, time.Second
	if err := cfg.Normalize(); err != nil {
		t.Fatal(err)
	}
	if cfg.RetryMax < cfg.RetryMin {
		t.Errorf("RetryMax %v below RetryMin %v", cfg.RetryMax, cfg.RetryMin)
	}
}

func TestSidebandMAC(t *testing.T) {
	dedicated := [6]byte{0x02, 0, 0, 0, 0, 2}
	shared := [6]byte{0x02, 0, 0, 0, 0, 3}
	tests := []struct {
		name string
		mode Mode
		mac  [6]byte
		side [6]byte
		want [6]byte
	}{
		{"dedicated, from the SKU", ModeDedicated, dedicated, shared, shared},
		{"dedicated, derived", ModeDedicated, dedicated, [6]byte{}, shared},
		{"shared uses the stack address", ModeShared, shared, dedicated, shared},
		{"failover uses the stack address on both", ModeFailover, dedicated, shared, dedicated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Mode, cfg.MAC, cfg.SidebandMAC, cfg.DMA = tt.mode, tt.mac, tt.side, make([]byte, 2*ftgmac100.DMABytes)
			if err := cfg.Normalize(); err != nil {
				t.Fatal(err)
			}
			if cfg.NCSI.MAC != tt.want {
				t.Errorf("NC-SI MAC %x, want %x", cfg.NCSI.MAC, tt.want)
			}
		})
	}
}

func TestParseMode(t *testing.T) {
	for _, m := range []Mode{ModeDedicated, ModeShared, ModeFailover} {
		got, err := ParseMode(m.String())
		if err != nil || got != m {
			t.Errorf("ParseMode(%q) = %v, %v", m, got, err)
		}
	}
	if _, err := ParseMode("bonded"); err == nil {
		t.Error("an unknown mode parsed")
	}
	if Mode(9).String() != "mode 9" || PortName(PortShared) != "shared" || PortName(PortDedicated) != "dedicated" {
		t.Error("names")
	}
}

func TestPortAddresses(t *testing.T) {
	dedicated := [6]byte{0xd8, 0x5e, 0xd3, 0x12, 0x3f, 0x13}
	sku := [6]byte{0xd8, 0x5e, 0xd3, 0x12, 0x3f, 0x14}
	if got := SharedMAC(dedicated, sku); got != sku {
		t.Errorf("SharedMAC with an SKU address = %x", got)
	}
	if got := SharedMAC(dedicated, [6]byte{}); got != sku {
		t.Errorf("derived SharedMAC = %x, want the dedicated address plus one", got)
	}
	for mode, want := range map[Mode][6]byte{ModeDedicated: dedicated, ModeShared: sku, ModeFailover: dedicated} {
		if got := mode.StackMAC(dedicated, sku); got != want {
			t.Errorf("%s: stack MAC %x, want %x", mode, got, want)
		}
	}
}

func TestDedicatedMAC(t *testing.T) {
	cfg := Config{MAC: [6]byte{2, 0, 0, 0, 0, 3}}
	if got := cfg.dedicatedMAC(); got != cfg.MAC {
		t.Errorf("without DedicatedMAC: %x", got)
	}
	cfg.DedicatedMAC = [6]byte{2, 0, 0, 0, 0, 2}
	if got := cfg.dedicatedMAC(); got != cfg.DedicatedMAC {
		t.Errorf("with DedicatedMAC: %x", got)
	}
}
