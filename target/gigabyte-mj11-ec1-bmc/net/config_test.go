// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"errors"
	"net/netip"
	"testing"
	"time"

	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
)

func TestNormalize(t *testing.T) {
	mac := [6]byte{0x02, 0, 0, 0, 0, 2}
	dma := make([]byte, ftgmac100.DMABytes)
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
	cfg.MAC, cfg.DMA = [6]byte{0x02, 0, 0, 0, 0, 2}, make([]byte, ftgmac100.DMABytes)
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
	cfg.MAC, cfg.DMA = [6]byte{0x02, 0, 0, 0, 0, 2}, make([]byte, ftgmac100.DMABytes)
	cfg.RetryMin, cfg.RetryMax = time.Minute, time.Second
	if err := cfg.Normalize(); err != nil {
		t.Fatal(err)
	}
	if cfg.RetryMax < cfg.RetryMin {
		t.Errorf("RetryMax %v below RetryMin %v", cfg.RetryMax, cfg.RetryMin)
	}
}
