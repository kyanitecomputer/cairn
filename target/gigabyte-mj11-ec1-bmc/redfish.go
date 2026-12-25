// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"

	"github.com/usbarmory/tamago/soc/aspeed/ast2500"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/buildinfo"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/facetui"
	"src.kyanite.computer/cairn/pkg/fru"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishunit"
	sercon "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/console"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/crash"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/eeprom"
	mjnet "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/net"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/redfish/gen"
)

// mj11ChassisType is what the board says of its enclosure to Redfish. The
// vendor FRU of the unit has chassis type 0x17, a rack-mount chassis, but
// RackMount makes the OCP Baseline profile require of Chassis what this
// target cannot yet give (Health, an indicator LED), so it stays Other until it
// can. A board in a known
// enclosure sets its own.
const mj11ChassisType = gen.ChassisTypeOther

// startRedfish builds the unit of the board for Redfish and the web UI. It runs no network code:
// the service opens no socket until an administrator exists. kept says
// whether the store survives a restart, as the flash store does and its RAM
// fallback does not; the accounts and certificates are then made again at
// every boot, and say so.
func startRedfish(cfg *config.Manager, store *cfgstore.Store, kept bool, mgmt *mjnet.Net, eep io.ReaderAt, ident sku.Identity, logs *redfishbmc.Logbook, host bmcdev.Chassis) *redfishunit.Unit {
	ucfg := redfishunit.DefaultConfig()
	ucfg.Cfg, ucfg.Store, ucfg.Kept = cfg, store, kept
	ucfg.Entropy = ast2500.RNGError
	ucfg.Prompt, ucfg.Say = sercon.SecretPrompt, sercon.Say
	ucfg.WebUI = facetui.Files()
	if mgmt != nil {
		p := platform(cfg, mgmt, eep, ident, logs, host)
		ucfg.Platform = &p
		ucfg.WaitAddress = func(ctx context.Context) bool { return mgmt.WaitReady(ctx).IsValid() }
	}
	u, err := redfishunit.New(ucfg)
	if err != nil {
		panic(err) // the configuration is built here; only a code change can break it
	}
	return u
}

// platform describes the board to the Redfish resources.
func platform(cfg *config.Manager, mgmt *mjnet.Net, eep io.ReaderAt, ident sku.Identity, logs *redfishbmc.Logbook, host bmcdev.Chassis) redfishbmc.Config {
	c := redfishbmc.DefaultConfig()
	id := readIdentity(eep)
	if id.Manufacturer == "" {
		id.Manufacturer = "Gigabyte"
	}
	if id.Model == "" {
		id.Model = "MJ11-EC1"
	}
	c.Identity = redfishbmc.Identity{
		Manufacturer: id.Manufacturer,
		Model:        id.Model,
		PartNumber:   id.PartNumber,
		SerialNumber: id.SerialNumber,
		AssetTag:     id.AssetTag,
		// Not the MAC address in use: an operator may change that one.
		UUID: redfishbmc.UUID("gigabyte-mj11-ec1-bmc", fmt.Sprintf("%x", ident.Mgmt)),
	}
	c.ChassisType = mj11ChassisType
	c.Firmware = firmware()
	c.Network = netView{cfg: cfg, mgmt: mgmt}
	c.Logs = logs
	c.Restart = crash.Restart
	c.Log = func(msg string, args ...any) { slog.Info(msg, append(args, slog.String(keys.Component, "redfish"))...) }
	// The driver cannot switch the host yet: no ComputerSystem.Reset.
	c.Chassis = host
	return c
}

// readIdentity reads the board FRU of the identity EEPROM. A missing or
// unreadable one gives an empty identity and a warning, not a failure.
func readIdentity(eep io.ReaderAt) fru.Identity {
	if eep == nil {
		slog.Warn("no identity EEPROM: the Redfish chassis has no serial number", slog.String(keys.Component, "redfish"))
		return fru.Identity{}
	}
	buf := make([]byte, eeprom.FRUWindow)
	if _, err := io.ReadFull(io.NewSectionReader(eep, int64(eeprom.FRUOffsets[0]), int64(len(buf))), buf); err != nil {
		slog.Warn("board FRU unreadable", slog.String(keys.Component, "redfish"), "err", err)
		return fru.Identity{}
	}
	img, err := fru.Parse(buf)
	if err != nil {
		slog.Warn("no FRU at the board FRU offset", slog.String(keys.Component, "redfish"), "err", err)
		return fru.Identity{}
	}
	return img.Identity()
}

// firmware reports the build: the revision of cairn as its version and every
// source tree of the image as a component.
func firmware() redfishbmc.Firmware {
	var fw redfishbmc.Firmware
	for _, c := range buildinfo.Components() {
		rev := c.Revision
		if len(rev) > 12 && c.Revision != buildinfo.Unknown {
			rev = rev[:12]
		}
		fw.Components = append(fw.Components, redfishbmc.Component{Name: c.Name, Revision: rev})
		if c.Name == "cairn" {
			fw.Version = rev
		}
	}
	return fw
}

// netView is the management network as the Redfish service sees it.
type netView struct {
	cfg  *config.Manager
	mgmt *mjnet.Net
}

func (n netView) Hostname() string { return n.cfg.Hostname() }

func (n netView) Interfaces() []redfishbmc.Interface {
	return []redfishbmc.Interface{n.mgmt.Status().Interface("eth0")}
}
