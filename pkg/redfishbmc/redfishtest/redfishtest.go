// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package redfishtest provides board data for exercising the resources of
// package redfishbmc without a board: a fake MJ11-EC1 with an identity, a DHCP
// lease, a few log records and a host whose power state can be set. The
// host Redfish server and the tests use it.
package redfishtest

import (
	"context"
	"log/slog"
	"net/netip"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/busview"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/core/telemetry"
	"src.kyanite.computer/core/telemetry/keys"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

// States is a redfishbmc.States that the test fills in. A host that is switched
// changes at once.
type States struct {
	State    *v1.BmcState
	Measured []busview.Sensor
	Driven   []*v1.FanReading

	mu   sync.Mutex
	host *v1.HostState
	led  *v1.IndicatorState
	// asked are the requests that were accepted, refuse is the answer to the
	// next ones.
	asked  []bmcdev.PowerRequest
	refuse error
}

// BMC implements redfishbmc.States.
func (s *States) BMC() *v1.BmcState { return s.State }

// Sensors implements redfishbmc.States.
func (s *States) Sensors() []busview.Sensor { return s.Measured }

// Fans implements [redfishbmc.States].
func (s *States) Fans() []*v1.FanReading { return s.Driven }

// Host implements redfishbmc.States.
func (s *States) Host() *v1.HostState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.host
}

// Indicators implements redfishbmc.States.
func (s *States) Indicators() *v1.IndicatorState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.led
}

// AddLocation gives the BMC a location LED.
func (s *States) AddLocation() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.led = new(v1.IndicatorState)
}

// SetLocation implements redfishbmc.States. Only the next request sees it.
func (s *States) SetLocation(_ context.Context, on bool, _, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuse != nil {
		return s.refuse
	}
	s.led = &v1.IndicatorState{LocationActive: on}
	return nil
}

// SetHost sets the power of the host and what can be done to it.
func (s *States) SetHost(power v1.PowerState, resets ...v1.ResetType) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.host = &v1.HostState{PowerState: power, Since: timestamppb.Now(), Cause: "test", ResetTypes: resets}
}

// Refuse lets all further requests fail with err.
func (s *States) Refuse(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse = err
}

// Asked returns the accepted requests.
func (s *States) Asked() []bmcdev.PowerRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked
}

// RequestPower implements redfishbmc.States.
func (s *States) RequestPower(_ context.Context, r bmcdev.PowerRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuse != nil {
		return s.refuse
	}
	s.asked = append(s.asked, r)
	power := v1.PowerState_POWER_STATE_ON
	if r.Action == bmcdev.ActionForceOff || r.Action == bmcdev.ActionGracefulOff {
		power = v1.PowerState_POWER_STATE_OFF
	}
	s.host = &v1.HostState{PowerState: power, Since: timestamppb.Now(), Cause: r.Action.String()}
	return nil
}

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
	Net    *Net
	Logs   *redfishbmc.Logbook
	States *States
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
	cfg.Host = true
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
