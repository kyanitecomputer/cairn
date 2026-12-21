// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package redfishunit assembles what a BMC target needs to offer Redfish over
// post-quantum HTTPS: the account database, the device certificates, the
// service that listens once an administrator exists, and the console commands
// that manage the accounts and opt out of the service.
//
// A target supplies what is hardware: the description of the board, the wait
// for a network address and the console's way to read a secret. Everything
// else is the same on every target, and runs on the host as well.
package redfishunit

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"src.kyanite.computer/cairn/pkg/blobkv"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/passhash"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/usercmd"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/cryptopolicy"
	"src.kyanite.computer/core/pqtls"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/redfish/auth"
)

// accountsKey is where the account database is kept in the store.
const accountsKey = "redfish.accounts"

// Errors returned by [Config.Normalize].
var (
	ErrNoConfig = errors.New("redfishunit: no system configuration")
	ErrNoPrompt = errors.New("redfishunit: no way to read a password")
)

// Config configures a [Unit].
type Config struct {
	// Cfg is the system configuration, which says whether Redfish is on.
	Cfg *config.Manager
	// Store keeps the accounts and, unless Certs is set, the certificates.
	// Nil keeps the accounts in RAM.
	Store *cfgstore.Store
	// Kept says whether Store survives a restart, as a flash store does and a
	// RAM one does not.
	Kept bool
	// Certs keeps the certificates instead of Store, for a target that has a
	// better place for them.
	Certs pqtls.Store
	// Platform describes the board to the Redfish resources. Nil means the
	// BMC has no network: the unit then has no service.
	Platform *redfishbmc.Config
	// WaitAddress blocks until the network has an address, see
	// [redfishbmc.ServiceConfig]. Nil does not wait.
	WaitAddress func(ctx context.Context) bool
	// Listen opens the listener, see [redfishbmc.ServiceConfig]. Nil listens
	// on Port.
	Listen func(port int) (net.Listener, error)
	// Port is the TCP port of the service. Default 443.
	Port int
	// TLSLevel is the pqtls policy level the listener starts at.
	TLSLevel cryptopolicy.Level
	// Hosts are the names the certificates are valid for. Default: the host
	// name of Cfg, as it is when the certificates are made.
	Hosts func() []string
	// Entropy reports whether the random number generator is healthy enough
	// to make keys. Nil means it is.
	Entropy func() error
	// Prompt reads a secret from the console, without echo.
	Prompt func(prompt string) (string, error)
	// Say writes a line to the console at once. Nil drops it.
	Say func(line string)
}

// DefaultConfig returns a configuration with the defaults, for the caller to
// fill in the system configuration and the console's prompt.
func DefaultConfig() Config {
	var c Config
	_ = c.Normalize()
	return c
}

// Normalize fills unset fields with their defaults and reports whether the
// configuration is usable.
func (c *Config) Normalize() error {
	if c.Say == nil {
		c.Say = func(string) {}
	}
	if c.Entropy == nil {
		c.Entropy = func() error { return nil }
	}
	if c.Hosts == nil && c.Cfg != nil {
		c.Hosts = func() []string { return []string{c.Cfg.Hostname()} }
	}
	switch {
	case c.Cfg == nil:
		return ErrNoConfig
	case c.Prompt == nil:
		return ErrNoPrompt
	}
	return nil
}

// Unit is what a target needs of Redfish: the service to supervise, the
// accounts it authenticates with and the console commands.
type Unit struct {
	// Service is the Redfish service, nil when the BMC has no network.
	Service *redfishbmc.Service
	// Accounts is the account database.
	Accounts *auth.Accounts
	// Users is the console command that manages the accounts.
	Users console.Command
	// Toggle is the console command that opts out of the service.
	Toggle console.Command
}

// Commands returns the console commands of the unit.
func (u *Unit) Commands() []console.Command {
	return []console.Command{u.Users, u.Toggle}
}

// New builds the Redfish service and the console commands. It runs no
// network code: the service opens no socket until an administrator exists.
func New(cfg Config) (*Unit, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	log := slog.With(slog.String(keys.Component, "redfish"))
	hasher, err := passhash.New(passhash.DefaultConfig())
	if err != nil {
		return nil, err
	}

	var blobs *blobkv.Store
	if cfg.Store != nil {
		blobs, err = blobkv.New(blobkv.Config{
			KV:         cfg.Store,
			IsNotFound: func(err error) bool { return errors.Is(err, cfgstore.ErrNotFound) },
		})
		if err != nil {
			return nil, err
		}
	}
	persistent := cfg.Kept && blobs != nil
	accounts, err := openAccounts(log, blobs, hasher, &persistent)
	if err != nil {
		return nil, err
	}
	if !persistent {
		warnVolatile(log, cfg.Certs != nil)
	}

	u := &Unit{Accounts: accounts}
	status := func() string { return "network not started" }
	if cfg.Platform != nil {
		h, err := redfishbmc.New(*cfg.Platform, accounts)
		if err != nil {
			return nil, err
		}
		scfg := redfishbmc.DefaultServiceConfig()
		scfg.Handler, scfg.Accounts = h, accounts
		scfg.Enabled = cfg.Cfg.RedfishEnabled
		scfg.WaitAddress = cfg.WaitAddress
		scfg.Listen, scfg.Port = cfg.Listen, cfg.Port
		scfg.TLSLevel = cfg.TLSLevel
		scfg.Certificates = certificates(log, cfg, blobs)
		if u.Service, err = redfishbmc.NewService(scfg); err != nil {
			return nil, err
		}
		status = func() string { return serviceStatus(u.Service) }
	}

	var notify func()
	if u.Service != nil {
		notify = u.Service.Notify
	}
	u.Users = usercmd.Command(usercmd.Options{
		Accounts:   accounts,
		Prompt:     cfg.Prompt,
		Say:        cfg.Say,
		Notify:     notify,
		Persistent: persistent,
		Status:     status,
	})
	u.Toggle = redfishCommand(cfg.Cfg, notify, cfg.Kept, status)
	return u, nil
}

// warnVolatile says what is lost at a restart.
func warnVolatile(log *slog.Logger, certsKept bool) {
	if certsKept {
		log.Warn("accounts are not kept over a restart: network management needs a new administrator at every boot")
		return
	}
	log.Warn("accounts and TLS certificates are not kept over a restart: network management needs a new administrator at every boot")
}

// certificates returns the function that provides the TLS certificates when
// the listener is about to open.
func certificates(log *slog.Logger, cfg Config, blobs *blobkv.Store) func() ([]tls.Certificate, error) {
	return func() ([]tls.Certificate, error) {
		start := time.Now()
		certs, res, err := pqtls.Provision(certConfig(cfg, blobs))
		if err != nil {
			return nil, err
		}
		logCerts(log, res, time.Since(start))
		return certs, nil
	}
}

// redfishCommand shows or sets whether Redfish is offered, the opt-out for a
// BMC that is not to be managed over the network. It takes effect at once, also
// when the setting cannot be stored. kept says whether the configuration
// survives a restart.
func redfishCommand(cfg *config.Manager, notify func(), kept bool, status func() string) console.Command {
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
			if len(args) == 0 {
				return "Redfish: " + onOff(cfg.RedfishEnabled()) + "\nNetwork management: " + status(), nil
			}
			on := args[0] == "on"
			if !on && args[0] != "off" {
				return usage, nil
			}
			err := cfg.SetRedfishEnabled(on)
			if notify != nil {
				notify()
			}
			out := "Redfish: " + onOff(on)
			if err != nil {
				out += fmt.Sprintf("\nThe setting could not be stored: %v", err)
			}
			if next := cfg.RedfishAtBoot(kept); next != on {
				out += "\nIt is not kept: Redfish is " + onOff(next) + " again after a restart"
			}
			return out, nil
		},
	}
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// openAccounts opens the account database in blobs, or in RAM when there is
// no store or it cannot be read; persistent is cleared then. A database that
// is there but unreadable is not replaced: the next save is the user's, who
// has been told.
func openAccounts(log *slog.Logger, blobs *blobkv.Store, hasher *passhash.Argon2id, persistent *bool) (*auth.Accounts, error) {
	if blobs != nil {
		a, err := auth.NewAccountsWith(blobkv.Value{Store: blobs, Name: accountsKey}, hasher)
		if err == nil {
			return a, nil
		}
		log.Error("account database unreadable, accounts are kept in RAM only", "err", err)
		*persistent = false
	}
	return auth.NewAccountsWith(&auth.Memory{}, hasher)
}

// certConfig is the certificate set of the BMC: the pqtls defaults, kept in
// the store under the names of the first releases, valid from a fixed date
// because the BMC has no clock at boot, and for long enough that a client may
// pin them.
func certConfig(cfg Config, blobs *blobkv.Store) pqtls.DeviceConfig {
	c := pqtls.DefaultDeviceConfig(cfg.Hosts()...)
	c.Certs = []pqtls.DeviceCert{
		{Type: pqtls.MLDSA65, Slot: pqtls.Slot{Cert: "dev.tls.mldsa65"}},
		{Type: pqtls.ECDSAP384, Slot: pqtls.Slot{Cert: "dev.tls.p384"}},
	}
	c.NotBefore = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	c.Validity = 25 * 365 * 24 * time.Hour
	c.Entropy = cfg.Entropy
	switch {
	case cfg.Certs != nil:
		c.Store = cfg.Certs
	case blobs != nil:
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
