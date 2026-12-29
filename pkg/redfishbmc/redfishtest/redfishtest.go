// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package redfishtest provides board data for exercising the resources of
// package redfishbmc without a board: a fake MJ11-EC1 with an identity, a DHCP
// lease, a few log records and a chassis whose power state can be set. The
// host Redfish server and the tests use it.
package redfishtest

import (
	"log/slog"
	"net/netip"
	"sync"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/busview"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/core/telemetry"
	"src.kyanite.computer/core/telemetry/keys"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

// Chassis is a bmcdev.Chassis with a power state the test chooses.
type Chassis struct {
	mu    sync.Mutex
	state bmcdev.PowerState
	// Sets records the SetPower calls, true for on.
	Sets []bool
}

// Model implements bmcdev.Chassis.
func (*Chassis) Model() string { return "Gigabyte MJ11-EC1" }

// Power implements bmcdev.Chassis.
func (c *Chassis) Power() bmcdev.PowerState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// SetPower implements bmcdev.Chassis.
func (c *Chassis) SetPower(on bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Sets = append(c.Sets, on)
	c.state = bmcdev.PowerOff
	if on {
		c.state = bmcdev.PowerOn
	}
	return nil
}

// States is a redfishbmc.States that the test fills in.
type States struct {
	State    *v1.BmcState
	Measured []busview.Sensor
}

// BMC implements redfishbmc.States.
func (s *States) BMC() *v1.BmcState { return s.State }

// Sensors implements redfishbmc.States.
func (s *States) Sensors() []busview.Sensor { return s.Measured }

// Net is a redfishbmc.Network with fixed ports.
type Net struct {
	Host  string
	Ports []redfishbmc.Interface
}

// Hostname implements redfishbmc.Network.
func (n *Net) Hostname() string { return n.Host }

// Interfaces implements redfishbmc.Network.
func (n *Net) Interfaces() []redfishbmc.Interface { return n.Ports }

// Board is the fake board.
type Board struct {
	Chassis *Chassis
	Net     *Net
	Logs    *redfishbmc.Logbook
	States  *States
	// Restarts counts the calls of the restart function.
	Restarts chan struct{}
}

// New returns a fake board with an unknown power state, like an MJ11 whose
// driver is a stub, and a log with a record of each severity.
func New() *Board {
	logs := redfishbmc.NewLogbook(0)
	at := time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC)
	for i, e := range []struct {
		level slog.Level
		msg   string
		comp  string
	}{
		{slog.LevelInfo, "telemetry ready", "boot"},
		{slog.LevelWarn, "network: no DHCP lease yet", "net"},
		{slog.LevelError, "rng: startup health test failed", "rng"},
	} {
		_ = logs.Append(telemetry.Entry{
			Time:    at.Add(time.Duration(i) * time.Second),
			Level:   e.level,
			Message: e.msg,
			Attrs:   []slog.Attr{slog.String(keys.Component, e.comp)},
		})
	}
	return &Board{
		Chassis: &Chassis{},
		Net: &Net{Host: "mj11-ec1-bmc", Ports: []redfishbmc.Interface{{
			ID:         "eth0",
			MAC:        [6]byte{0x02, 0x00, 0x00, 0x12, 0x34, 0x56},
			Up:         true,
			SpeedMbps:  1000,
			FullDuplex: true,
			DHCP:       true,
			Address:    netip.MustParsePrefix("10.0.2.15/24"),
			Origin:     redfishbmc.OriginDHCP,
			Gateway:    netip.MustParseAddr("10.0.2.2"),
			DNS:        []netip.Addr{netip.MustParseAddr("10.0.2.3")},
			Fallback:   netip.MustParsePrefix("192.168.0.2/24"),
		}}},
		Logs:     logs,
		States:   &States{},
		Restarts: make(chan struct{}, 1),
	}
}

// Config returns the redfishbmc configuration of the board.
func (b *Board) Config() redfishbmc.Config {
	cfg := redfishbmc.DefaultConfig()
	cfg.Identity = redfishbmc.Identity{
		Manufacturer: "Gigabyte",
		Model:        "MJ11-EC1",
		PartNumber:   "9MJ11EC1NR-00",
		SerialNumber: "SN-FAKE-0001",
		AssetTag:     "rack-7",
		UUID:         redfishbmc.UUID("mj11-ec1", "02:00:00:12:34:56"),
	}
	cfg.Firmware = redfishbmc.Firmware{
		Version: "0123456789ab",
		Components: []redfishbmc.Component{
			{Name: "cairn", Revision: "0123456789ab"},
			{Name: "core", Revision: "fedcba987654"},
		},
	}
	cfg.Chassis = b.Chassis
	cfg.Network = b.Net
	cfg.Logs = b.Logs
	cfg.States = b.States
	cfg.Restart = func(string) {
		select {
		case b.Restarts <- struct{}{}:
		default:
		}
	}
	return cfg
}
