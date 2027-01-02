// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build linux

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"

	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/bmccmd"
	"src.kyanite.computer/cairn/pkg/control"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
	"src.kyanite.computer/cairn/pkg/sensor"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/core/watchdog"
)

// platform is the host in the place of the chip.
type platform Sim

var _ interface {
	cairn.Platform
	cairn.Restarter
	cairn.Measurer
} = (*platform)(nil)

func (*platform) Name() string { return "host simulation" }

func (p *platform) Console() io.ReadWriter {
	return struct {
		io.Reader
		io.Writer
	}{p.cfg.In, p.cfg.Out}
}

func (*platform) Entropy() error           { return nil }
func (*platform) Watchdog() watchdog.Timer { return nil }
func (*platform) MemoryLimit() int64       { return 0 }

func (p *platform) Fail(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
}

// Restart ends the simulator: there is no board to restart, and the store in
// RAM would not survive it.
func (p *platform) Restart() {
	slog.Info("restart: the simulator exits", slog.String(keys.Component, "sim"))
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		p.cancel()
	}
}

// simSensors has a sensor of each kind, and one that cannot be read.
func simSensors() []cairn.Control {
	return []cairn.Control{{Name: "sensors", Sensors: []cairn.Sensor{
		{Sensor: control.Sensor{Name: "P_12V", Kind: control.ADC}, Limits: sensor.Limits{LowerWarning: 10.8, UpperWarning: 13.2}},
		{Sensor: control.Sensor{Name: "CPU_TEMP", Kind: control.SBTSI}, Limits: sensor.Limits{UpperWarning: 88, UpperCritical: 93}},
		{Sensor: control.Sensor{Name: "BOARD_TEMP", Kind: control.TMP75}, Limits: sensor.Limits{UpperWarning: 85, UpperCritical: 90}},
		{Sensor: control.Sensor{Name: "CPU_FAN", Kind: control.Tach}, Limits: sensor.Limits{LowerWarning: 300, LowerCritical: 150}},
	}}}
}

func (*platform) Measure([]control.Sensor, []control.Fan) (control.Driver, error) {
	return driver{}, nil
}

// driver has values that never change.
type driver struct{}

var errNoAnswer = errors.New("no answer")

func (driver) Read(s control.Sensor) (int32, error) {
	switch s.Kind {
	case control.ADC:
		return 12_080, nil
	case control.Tach:
		return 2_150, nil
	case control.SBTSI:
		return 48_500, nil
	}
	return 0, errNoAnswer
}

func (driver) SetDuty(uint32, int) error { return errors.ErrUnsupported }
func (driver) Release(uint32) error      { return nil }

// identity is what an EEPROM would tell.
type identity struct{}

func (identity) Read() (cairn.Facts, error) {
	id := redfishtest.New().Config().Identity
	return cairn.Facts{
		PartNumber: id.PartNumber, SerialNumber: id.SerialNumber, AssetTag: id.AssetTag,
		Unique: "02:00:00:12:34:56",
	}, nil
}

// network has the ports of the fake board. The sockets are those of the host.
type network struct{ ports []redfishbmc.Interface }

func (n network) Start(cairn.NetworkConfig) (cairn.Link, error) { return n, nil }

func (n network) Interfaces() []redfishbmc.Interface { return n.ports }

func (n network) WaitReady(context.Context) netip.Addr { return n.ports[0].Address.Addr() }

func (n network) Sections() []bmccmd.Section {
	return []bmccmd.Section{{Name: "net", Help: "management ports", Text: func() string { return netText(n.ports) }}}
}
