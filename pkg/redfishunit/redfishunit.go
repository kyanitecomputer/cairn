// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package redfishunit assembles what a BMC target needs to offer Redfish and the
// web UI over post-quantum HTTPS: the account store, the device certificates, the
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
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"time"

	"src.kyanite.computer/cairn/pkg/accountstore"
	"src.kyanite.computer/cairn/pkg/blobkv"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/usercmd"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/cryptopolicy"
	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/core/passhash"
	"src.kyanite.computer/core/pqtls"
	"src.kyanite.computer/core/session"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/redfish/auth"
)

const (
	// identityNamespace is the namespace of the store that holds the
	// accounts, one record each.
	identityNamespace = "identity"
	// legacyAccountsKey is where the first releases kept the accounts, as a
	// single blob of the configuration namespace.
	legacyAccountsKey = "redfish.accounts"
)

// Errors returned by [Config.Normalize].
var (
	ErrNoConfig = errors.New("redfishunit: no system configuration")
	ErrNoPrompt = errors.New("redfishunit: no way to read a password")
)

// Config configures a [Unit].
type Config struct {
	// Cfg is the system configuration, which says whether Redfish is on.
	Cfg *config.Manager
	// Store keeps the accounts, in a namespace of their own, and unless
	// Certs is set, the certificates. Its pages must hold an account with its
	// SSH keys: a RAM store needs cfgstore.OpenRAMPage with MaxRAMPageSize.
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
	// WebUI has the files of the web UI, in the form that package webui/static of
	// core takes. Nil means the image has none.
	WebUI fs.FS
	// ListenHTTP opens the listener of port 80, which sends browsers to HTTPS
	// while the web UI is on. Nil listens on port 80.
	ListenHTTP func(port int) (net.Listener, error)
	// NoRedirect leaves port 80 closed, for a service that is not on port 443.
	NoRedirect bool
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
	// Redirect is the service on port 80, to supervise as well. Nil without a
	// network or a web UI.
	Redirect *redfishbmc.Service
	// Accounts is the account store as Redfish and the console use it.
	Accounts auth.AccountStore
	// Identity is the account store itself, for the surfaces that are not
	// Redfish.
	Identity *identity.Store
	// Sessions are the open sessions of Redfish and every other surface that
	// has some.
	Sessions *session.Table
	// Eraser erases the password hashes and private keys that were replaced or
	// deleted from the flash. Its Run is for the target to supervise, also
	// without a network. Nil when the store is not kept.
	Eraser *cfgstore.Eraser
	// Users is the console command that manages the accounts.
	Users console.Command
	// Toggle is the console command that opts out of Redfish.
	Toggle console.Command
	// WebUI is the console command that turns the web UI on and off, without a
	// name if the image has none.
	WebUI console.Command
}

// Commands returns the console commands of the unit.
func (u *Unit) Commands() []console.Command {
	cmds := []console.Command{u.Users, u.Toggle}
	if u.WebUI.Name != "" {
		cmds = append(cmds, u.WebUI)
	}
	return cmds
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

	eraser, beginErase := openEraser(log, cfg)
	var blobs *blobkv.Store
	if cfg.Store != nil {
		blobs, err = blobkv.New(blobkv.Config{
			KV:         cfg.Store,
			IsNotFound: func(err error) bool { return errors.Is(err, cfgstore.ErrNotFound) },
			BeginErase: beginErase,
		})
		if err != nil {
			return nil, err
		}
	}
	persistent := cfg.Kept && blobs != nil
	var id *identity.Store
	audit := accountstore.NewAudit(func(name string) bool {
		_, ok := id.Get(name)
		return ok
	}).Log
	id, err = openIdentity(log, cfg.Store, hasher, audit, beginErase, &persistent)
	if err != nil {
		return nil, err
	}
	if blobs != nil {
		dropLegacyAccounts(log, blobs, persistent && id.HasEnabledAdmin())
	}
	if !persistent {
		warnVolatile(log, cfg.Certs != nil)
	}

	scfg := session.DefaultConfig()
	scfg.Accounts, scfg.Audit = id, audit
	sessions, err := session.New(scfg)
	if err != nil {
		return nil, err
	}

	accounts := accountstore.New(id, audit)
	u := &Unit{Accounts: accounts, Identity: id, Sessions: sessions, Eraser: eraser}
	status := func() string { return "network not started" }
	if cfg.Platform != nil {
		platform := *cfg.Platform
		platform.Sessions = accountstore.Sessions{Table: sessions}
		h, err := redfishbmc.New(platform, accounts)
		if err != nil {
			return nil, err
		}
		scfg := redfishbmc.DefaultServiceConfig()
		front, err := newFront(cfg, accountstore.Basic(h), func() http.Handler { return newAPI(id, sessions) })
		if err != nil {
			return nil, err
		}
		scfg.Handler, scfg.Accounts = front, accounts
		scfg.Enabled = front.enabled
		scfg.WaitAddress = cfg.WaitAddress
		scfg.Listen, scfg.Port = cfg.Listen, cfg.Port
		scfg.TLSLevel = cfg.TLSLevel
		scfg.Certificates = certificates(log, cfg, blobs)
		if u.Service, err = redfishbmc.NewService(scfg); err != nil {
			return nil, err
		}
		if u.Redirect, err = newRedirect(cfg, accounts, u.Service); err != nil {
			return nil, err
		}
		status = func() string { return serviceStatus(u.Service) + front.offers(u.Service) }
	}

	u.Users = usercmd.Command(usercmd.Options{
		Accounts:   accounts,
		Damaged:    id.Damaged,
		Remove:     id.RemoveDamaged,
		Prompt:     cfg.Prompt,
		Say:        cfg.Say,
		Notify:     u.notify,
		Persistent: persistent,
		Status:     status,
	})
	u.Toggle = toggle{
		name: "redfish", label: "Redfish",
		help:    "Redfish over HTTPS is offered (on once an administrator exists and the network has an address)",
		enabled: cfg.Cfg.RedfishEnabled, set: cfg.Cfg.SetRedfishEnabled, atBoot: cfg.Cfg.RedfishAtBoot,
	}.command(u, cfg.Kept, status)
	if cfg.WebUI != nil {
		u.WebUI = toggle{
			name: "webui", label: "Web UI",
			help:    "the web UI is offered over HTTPS, under the same conditions as Redfish",
			enabled: cfg.Cfg.WebUIEnabled, set: cfg.Cfg.SetWebUIEnabled, atBoot: cfg.Cfg.WebUIAtBoot,
		}.command(u, cfg.Kept, status)
	}
	return u, nil
}

// notify tells the services that something they wait for may have changed.
func (u *Unit) notify() {
	for _, s := range []*redfishbmc.Service{u.Service, u.Redirect} {
		if s != nil {
			s.Notify()
		}
	}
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

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// openEraser returns the eraser of the store and its Begin. Without a store that
// is kept, or if the eraser does not open, it is nil and begin does nothing.
func openEraser(log *slog.Logger, cfg Config) (e *cfgstore.Eraser, begin func() (end func())) {
	none := func() func() { return func() {} }
	if cfg.Store == nil || !cfg.Kept {
		return nil, none
	}
	e, err := cfgstore.NewEraser(cfg.Store, cfgstore.DefaultEraserConfig())
	if err != nil {
		log.Error("replaced and deleted passwords and keys are not erased from the flash", "err", err)
		return nil, none
	}
	return e, e.Begin
}

// openIdentity opens the account store in a namespace of store, or in RAM
// when there is no store or it cannot be read; persistent is cleared then.
// Accounts that are stored but unreadable are not replaced: they are left out
// until the user deletes them.
func openIdentity(log *slog.Logger, store *cfgstore.Store, hasher identity.Hasher, audit func(identity.Event), beginErase func() func(), persistent *bool) (*identity.Store, error) {
	cfg := identity.DefaultConfig()
	cfg.Hasher = hasher
	cfg.Audit = audit
	if store != nil {
		kept := cfg
		kept.BeginErase = beginErase
		id, err := openNamespace(kept, store)
		if err == nil {
			logDamaged(log, id.Damaged())
			return id, nil
		}
		log.Error("account store unreadable, accounts are kept in RAM only", "err", err)
		*persistent = false
	}
	cfg.Storage = &identity.Memory{}
	return identity.New(cfg)
}

func openNamespace(cfg identity.Config, store *cfgstore.Store) (*identity.Store, error) {
	ns, err := store.Namespace(identityNamespace)
	if err != nil {
		return nil, err
	}
	cfg.Storage = identity.NewKVStorage(ns)
	return identity.New(cfg)
}

// logDamaged says what of the account store cannot be read and what follows.
func logDamaged(log *slog.Logger, keys []string) {
	accounts := len(keys)
	if slices.Contains(keys, identity.PolicyKey) {
		accounts--
		log.Error("the stored account settings are unreadable: the defaults hold, with Basic authentication disabled, until they are set again or user repair saves these")
	}
	if accounts > 0 {
		log.Error("stored accounts are unreadable and left out: user repair deletes them", "count", accounts)
	}
}

// dropLegacyAccounts deletes the accounts of the first releases, which are
// not carried over, once they are replaced: a kept store has an enabled
// Administrator. Until then an earlier image still finds them.
func dropLegacyAccounts(log *slog.Logger, blobs *blobkv.Store, replaced bool) {
	data, err := blobs.Load(legacyAccountsKey)
	switch {
	case err != nil:
		log.Error("cannot read the accounts of an earlier version, they stay in the store", "err", err)
	case data == nil:
	case !replaced:
		log.Warn("the accounts of an earlier version are not used: create an administrator with user add on this console, until then Redfish stays off")
	default:
		if err := blobs.Delete(legacyAccountsKey); err != nil {
			log.Error("cannot delete the accounts of an earlier version", "err", err)
			return
		}
		log.Info("the accounts of an earlier version were deleted, as they are replaced")
	}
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
