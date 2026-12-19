// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/usbarmory/tamago/soc/aspeed/ast2500"

	"src.kyanite.computer/cairn/pkg/blobkv"
	"src.kyanite.computer/cairn/pkg/buildinfo"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/fru"
	"src.kyanite.computer/cairn/pkg/passhash"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/usercmd"
	sercon "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/console"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/crash"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/eeprom"
	mjnet "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/net"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/pqtls"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/redfish/auth"
	"src.kyanite.computer/redfish/gen"
)

// mj11ChassisType is what the board says of its enclosure to Redfish. The
// vendor FRU of the unit has chassis type 0x17, a rack-mount chassis, but
// RackMount makes the OCP Baseline profile require of Chassis what this
// target cannot yet give (PowerState from a real chassis driver, Health, an
// indicator LED), so it stays Other until it can. A board in a known
// enclosure sets its own.
const mj11ChassisType = gen.ChassisTypeOther

// storePersistent is whether the configuration store keeps what it holds over
// a restart. It is RAM until the flash store lands, so the accounts and the
// TLS certificates are made again after every restart, and say so.
const storePersistent = false

// accountsKey is where the account database is kept in the store.
const accountsKey = "redfish.accounts"

// redfishUnit is what main needs of the Redfish service: the service to
// supervise, nil without a network, and the console command that manages the
// accounts it authenticates with and the one that opts out of the service.
type redfishUnit struct {
	svc    *redfishbmc.Service
	users  console.Command
	toggle console.Command
}

// startRedfish builds the Redfish service and the user command. It runs no
// network code: the service opens no socket until an administrator exists.
func startRedfish(cfg *config.Manager, store *cfgstore.Store, mgmt *mjnet.Net, eep io.ReaderAt, logs *redfishbmc.Logbook) redfishUnit {
	log := slog.With(slog.String(keys.Component, "redfish"))
	hasher, err := passhash.New(passhash.DefaultConfig())
	if err != nil {
		panic(err) // the default cost is valid; only a code change can break it
	}

	var blobs *blobkv.Store
	if store != nil {
		blobs, err = blobkv.New(blobkv.Config{
			KV:         store,
			IsNotFound: func(err error) bool { return errors.Is(err, cfgstore.ErrNotFound) },
		})
		if err != nil {
			panic(err) // the config is two fixed fields
		}
	}
	persistent := storePersistent && blobs != nil
	accounts := openAccounts(log, blobs, hasher, &persistent)
	if !persistent {
		log.Warn("accounts and TLS certificates are not kept over a restart: network management needs a new administrator at every boot")
	}

	u := redfishUnit{}
	var status func() string
	if mgmt != nil {
		h, err := redfishbmc.New(platform(cfg, mgmt, eep, logs), accounts)
		if err != nil {
			panic(err) // the platform description is built here
		}
		scfg := redfishbmc.DefaultServiceConfig()
		scfg.Handler, scfg.Accounts = h, accounts
		scfg.Enabled = cfg.RedfishEnabled
		scfg.WaitAddress = func(ctx context.Context) bool { return mgmt.WaitReady(ctx).IsValid() }
		scfg.Certificates = func() ([]tls.Certificate, error) {
			start := time.Now()
			certs, res, err := pqtls.Provision(certConfig(cfg.Hostname(), blobs))
			if err != nil {
				return nil, err
			}
			logCerts(log, res, time.Since(start))
			return certs, nil
		}
		if u.svc, err = redfishbmc.NewService(scfg); err != nil {
			panic(err) // the service configuration is built here
		}
		status = func() string { return serviceStatus(u.svc) }
	} else {
		status = func() string { return "network not started" }
	}

	var notify func()
	if u.svc != nil {
		notify = u.svc.Notify
	}
	u.users = usercmd.Command(usercmd.Options{
		Accounts:   accounts,
		Prompt:     sercon.SecretPrompt,
		Say:        sercon.Say,
		Notify:     notify,
		Persistent: persistent,
		Status:     status,
	})
	u.toggle = redfishCommand(cfg, notify, persistent, status)
	return u
}

// redfishCommand shows or sets whether Redfish is offered, the opt-out for a
// BMC that is not to be managed over the network. It takes effect for a
// listener that is not open yet.
func redfishCommand(cfg *config.Manager, notify func(), persistent bool, status func() string) console.Command {
	const usage = "usage: redfish [on|off]"
	return console.Command{
		Name: "redfish",
		Help: "redfish [on|off] — show or set whether Redfish over HTTPS is offered (on once an administrator exists and the network has an address)",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"on", "off"}
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			if len(args) > 1 {
				return usage, nil
			}
			if len(args) == 1 {
				on := args[0] == "on"
				if !on && args[0] != "off" {
					return usage, nil
				}
				if err := cfg.SetRedfishEnabled(on); err != nil {
					return "", err
				}
				if notify != nil {
					notify()
				}
			}
			out := "Redfish: off"
			if cfg.RedfishEnabled() {
				out = "Redfish: on"
			}
			if len(args) == 0 {
				out += "\nNetwork management: " + status()
			}
			if len(args) == 1 && !persistent {
				out += "\nThe setting is not kept over a restart: the factory default applies again"
			}
			if len(args) == 1 && args[0] == "off" {
				out += "\nA listener that is already open stays until the BMC restarts"
			}
			return out, nil
		},
	}
}

// openAccounts opens the account database in blobs, or in RAM when there is
// no store or it cannot be read; persistent is cleared then. A database that
// is there but unreadable is not replaced: the next save is the user's, who
// has been told.
func openAccounts(log *slog.Logger, blobs *blobkv.Store, hasher *passhash.Argon2id, persistent *bool) *auth.Accounts {
	if blobs != nil {
		a, err := auth.NewAccountsWith(blobkv.Value{Store: blobs, Name: accountsKey}, hasher)
		if err == nil {
			return a
		}
		log.Error("account database unreadable, accounts are kept in RAM only", "err", err)
		*persistent = false
	}
	a, err := auth.NewAccountsWith(&auth.Memory{}, hasher)
	if err != nil {
		panic(err) // an empty in-memory database always loads
	}
	return a
}

// certConfig is the certificate set of the BMC: the pqtls defaults, kept in
// blobs under the names of the first releases, valid from a fixed date because
// the BMC has no clock at boot, and for long enough that a client may pin them.
func certConfig(host string, blobs *blobkv.Store) pqtls.DeviceConfig {
	c := pqtls.DefaultDeviceConfig(host)
	c.Certs = []pqtls.DeviceCert{
		{Type: pqtls.MLDSA65, Slot: pqtls.Slot{Cert: "dev.tls.mldsa65"}},
		{Type: pqtls.ECDSAP384, Slot: pqtls.Slot{Cert: "dev.tls.p384"}},
	}
	c.NotBefore = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	c.Validity = 25 * 365 * 24 * time.Hour
	c.Entropy = ast2500.RNGError
	if blobs != nil {
		c.Store = blobkv.Certs{Store: blobs}
	}
	return c
}

func logCerts(log *slog.Logger, res pqtls.Result, took time.Duration) {
	switch {
	case res.Generated == 0:
		log.Info("TLS certificates loaded from the store")
	case res.Persisted:
		log.Info("TLS certificates generated and stored", "count", res.Generated, "took", took.Round(time.Millisecond))
	default:
		log.Warn("TLS certificates generated for this boot only: clients that pinned them must again",
			"count", res.Generated, "took", took.Round(time.Millisecond), "save", res.SaveErr)
	}
	if res.Corrupt {
		log.Warn("a stored TLS certificate was unreadable and was replaced")
	}
}

func serviceStatus(svc *redfishbmc.Service) string {
	st, err := svc.Status()
	if err != nil {
		return fmt.Sprintf("%s: %v", st, err)
	}
	return string(st)
}

// platform describes the board to the Redfish resources.
func platform(cfg *config.Manager, mgmt *mjnet.Net, eep io.ReaderAt, logs *redfishbmc.Logbook) redfishbmc.Config {
	c := redfishbmc.DefaultConfig()
	id := readIdentity(eep)
	if id.Manufacturer == "" {
		id.Manufacturer = "Gigabyte"
	}
	if id.Model == "" {
		id.Model = "MJ11-EC1"
	}
	mac := cfg.MgmtMAC()
	c.Identity = redfishbmc.Identity{
		Manufacturer: id.Manufacturer,
		Model:        id.Model,
		PartNumber:   id.PartNumber,
		SerialNumber: id.SerialNumber,
		AssetTag:     id.AssetTag,
		UUID:         redfishbmc.UUID("gigabyte-mj11-ec1-bmc", fmt.Sprintf("%x", mac)),
	}
	c.ChassisType = mj11ChassisType
	c.Firmware = firmware()
	c.Network = netView{cfg: cfg, mgmt: mgmt}
	c.Logs = logs
	c.Restart = crash.Restart
	c.Log = func(msg string, args ...any) { slog.Info(msg, append(args, slog.String(keys.Component, "redfish"))...) }
	// The chassis driver is a stub that only remembers what it was told, so
	// its power state is not reported and ComputerSystem.Reset is not offered.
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
	return []redfishbmc.Interface{n.mgmt.Status().Interface("eth0", n.cfg.MgmtIP())}
}
