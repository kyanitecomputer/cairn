// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package redfishbmc serves the Redfish resources of a BMC from the data a
// platform target provides: the ServiceRoot, the Chassis with the identity of
// its FRU, its sensors and fans, the ComputerSystem with the host power state, the Manager with its
// firmware, network protocols, Ethernet interfaces and log, the
// UpdateService inventory, and the account and session services.
//
// The package knows no board. A target describes itself with a [Config]
// (identity, firmware, network and log sources, a restart function) and
// gets an http.Handler that is built on redfish's generated resources and
// authenticates every request but the few DSP0266 makes public. Nothing here
// listens on a socket; see [Service] for the listener that starts once an
// account exists.
//
// The resources are read-only for now: a PATCH of a property that the schema
// makes writable is refused with PropertyNotWritable. One that has only
// properties the redfish library does not know as writable changes nothing and
// is not refused, as the library drops them before this package sees them.
// The reset types of the system are those that the state of the host lists.
package redfishbmc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/busview"
	"src.kyanite.computer/redfish/auth"
	"src.kyanite.computer/redfish/gen"
	"src.kyanite.computer/redfish/task"
	"src.kyanite.computer/redfish/update"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

// The ids of the resources.
const (
	chassisID  = "1"
	systemID   = "1"
	managerID  = "bmc"
	logID      = "Log"
	firmwareID = "bmc"
)

// Identity is what the FRU says about the unit, and the stable UUID the
// resources derive theirs from.
type Identity struct {
	Manufacturer string
	Model        string
	PartNumber   string
	SerialNumber string
	AssetTag     string
	// UUID names this BMC in the ServiceRoot and the Manager. It must be
	// the same at every boot: derive it with [UUID] from something that is,
	// such as the management MAC.
	UUID string
}

// Component is one source tree that went into the firmware.
type Component struct {
	Name     string
	Revision string
}

// Firmware describes the running BMC firmware.
type Firmware struct {
	// Version is what the Manager and the firmware inventory report.
	Version string
	// Components are listed in the software inventory, one entry each.
	Components []Component
}

// Interface is the state of one Ethernet port.
type Interface struct {
	// ID is the id of the resource, for example "eth0".
	ID string
	// MAC is the station address.
	MAC [6]byte
	// Up is the link state; SpeedMbps and FullDuplex are valid when it is up.
	Up         bool
	SpeedMbps  int
	FullDuplex bool
	// DHCP is whether the port asks for a lease.
	DHCP bool
	// Address is the address and prefix in use, invalid when there is none,
	// and Origin where it came from: [OriginDHCP], [OriginStatic] or
	// [OriginNone].
	Address netip.Prefix
	Origin  string
	Gateway netip.Addr
	DNS     []netip.Addr
	// Fallback is the static address used when DHCP gets no answer, invalid
	// when there is none.
	Fallback netip.Prefix
}

// Origins of an interface address.
const (
	OriginNone   = "none"
	OriginDHCP   = "dhcp"
	OriginStatic = "static"
)

// Network is what the Manager reports about the management network.
type Network interface {
	// Hostname is the name the BMC announces.
	Hostname() string
	// Interfaces returns the ports, in a stable order.
	Interfaces() []Interface
}

// LogEntry is one record of the BMC log.
type LogEntry struct {
	// ID is the sequence number of the record. It grows with every record
	// and is never used again while the BMC runs, so that a client can tell
	// what it has read.
	ID      uint64
	Time    time.Time
	Level   Severity
	Message string
	// Component names the part of the BMC that logged it, if it said.
	Component string
}

// Severity is the severity of a record.
type Severity uint8

// The severities of the Redfish log entries.
const (
	SeverityOK Severity = iota
	SeverityWarning
	SeverityCritical
)

// Logs is the log the LogService serves.
type Logs interface {
	// Entries returns the kept records, oldest first.
	Entries() []LogEntry
	// Clear forgets them.
	Clear()
	// Persistent is whether the records survive a restart of the BMC.
	Persistent() bool
}

// States is the last known state of the BMC, its host and its sensors, as a
// [busview.View] has it.
type States interface {
	// BMC returns nil if the state is not known.
	BMC() *v1.BmcState
	// Host returns nil if the state is not known.
	Host() *v1.HostState
	Sensors() []busview.Sensor
	// Fans returns what the fan control does. A fan may be missing.
	Fans() []*v1.FanReading
	// Indicators returns nil if the BMC has no location LED.
	Indicators() *v1.IndicatorState
	// RequestPower returns once the request was accepted or refused.
	RequestPower(ctx context.Context, r bmcdev.PowerRequest) error
	// SetLocation switches the location LED.
	SetLocation(ctx context.Context, on bool, account, source string) error
}

type noStates struct{}

func (noStates) BMC() *v1.BmcState              { return nil }
func (noStates) Host() *v1.HostState            { return nil }
func (noStates) Fans() []*v1.FanReading         { return nil }
func (noStates) Sensors() []busview.Sensor      { return nil }
func (noStates) Indicators() *v1.IndicatorState { return nil }

func (noStates) SetLocation(context.Context, bool, string, string) error {
	return busview.ErrNoLocation
}

func (noStates) RequestPower(context.Context, bmcdev.PowerRequest) error {
	return bmcdev.ErrPowerUnsupported
}

// Restore is the setting of what happens to the host after a power loss. The
// values are the ones of package config.
type Restore interface {
	PowerRestore() string
	PowerOnDelay() time.Duration
	// SetRestore refuses a wrong value with [config.ErrInvalidValue].
	SetRestore(policy string, delay time.Duration) error
}

// Config describes the platform to the Redfish resources.
type Config struct {
	Identity Identity
	Firmware Firmware
	// Sessions keeps the sessions, for a BMC whose other surfaces have some
	// too. Nil means the handler has its own.
	Sessions auth.SessionStore
	// Host says whether the BMC has a host. Without one there is no
	// ComputerSystem.
	Host bool
	// Network supplies the management network; nil serves no interfaces.
	Network Network
	// Logs supplies the log; nil serves an empty one.
	Logs Logs
	// States is what the services of the BMC tell about themselves, and the
	// way to ask for something. Nil knows nothing: no sensors and no health.
	States States
	// Restore is nil if the BMC cannot switch the host on.
	Restore Restore
	// HostSSHPort is the port for the serial console of the host, zero if there
	// is none.
	HostSSHPort int
	// Restart restarts the BMC for Manager.Reset, after the response was
	// sent, for the account that asked. It does not return unless the
	// restart is refused. Nil does not offer the action.
	Restart func(account string)
	// RestartDelay is how long after the response the restart runs, so that
	// the response gets out. Default [DefaultRestartDelay].
	RestartDelay time.Duration
	// ChassisType is the form of the chassis. Default Other: a board
	// target does not know its enclosure.
	ChassisType gen.ChassisType
	// HTTPSPort is the port the service listens on, reported in the
	// network protocols. Default 443.
	HTTPSPort int
	// Log is told what the actions did, with the user who asked; nil
	// drops it.
	Log func(msg string, args ...any)
}

// DefaultRestartDelay is the default [Config.RestartDelay].
const DefaultRestartDelay = time.Second

// DefaultConfig returns a configuration with the defaults and no
// platform; the target sets the rest.
func DefaultConfig() Config {
	var c Config
	_ = c.Normalize()
	return c
}

// Errors returned by [Config.Normalize].
var (
	ErrBadPort  = errors.New("redfishbmc: bad HTTPS port")
	ErrBadDelay = errors.New("redfishbmc: negative restart delay")
)

// Normalize fills unset fields with their defaults and reports whether the
// configuration is usable.
func (c *Config) Normalize() error {
	if c.RestartDelay == 0 {
		c.RestartDelay = DefaultRestartDelay
	}
	if c.ChassisType == "" {
		c.ChassisType = gen.ChassisTypeOther
	}
	if c.HTTPSPort == 0 {
		c.HTTPSPort = 443
	}
	if c.Log == nil {
		c.Log = func(string, ...any) {}
	}
	if c.Network == nil {
		c.Network = noNetwork{}
	}
	if c.Logs == nil {
		c.Logs = noLogs{}
	}
	if c.States == nil {
		c.States = noStates{}
	}
	switch {
	case c.HTTPSPort < 1 || c.HTTPSPort > 65535:
		return fmt.Errorf("%w: %d", ErrBadPort, c.HTTPSPort)
	case c.RestartDelay < 0:
		return ErrBadDelay
	}
	return nil
}

type noNetwork struct{}

func (noNetwork) Hostname() string        { return "" }
func (noNetwork) Interfaces() []Interface { return nil }

type noLogs struct{}

func (noLogs) Entries() []LogEntry { return nil }
func (noLogs) Clear()              {}
func (noLogs) Persistent() bool    { return false }

// Handler serves the Redfish API of a platform.
type Handler struct {
	cfg   Config
	mux   *http.ServeMux
	authn *auth.Service
	// handler is mux behind the authentication.
	handler http.Handler
}

// New returns the handler of the platform cfg describes, which authenticates
// requests against accounts.
func New(cfg Config, accounts auth.AccountStore) (*Handler, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	if id := &cfg.Identity; id.UUID == "" {
		id.UUID = UUID(id.Manufacturer, id.Model, id.SerialNumber)
	}
	h := &Handler{cfg: cfg, mux: http.NewServeMux(), authn: auth.New(accounts)}
	h.authn.Sessions = cfg.Sessions
	h.register()
	return h, nil
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var restart restartRequest
	h.handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), restartKey{}, &restart)))
	if restart.asked {
		// The client may take its time to read the response.
		_ = http.NewResponseController(w).Flush()
		time.AfterFunc(h.cfg.RestartDelay, func() { h.cfg.Restart(restart.account) })
	}
}

// restartKey is the context key of the *restartRequest that asks for a restart
// once the request is answered.
type restartKey struct{}

type restartRequest struct {
	asked   bool
	account string
}

// register wires the resources to their providers.
func (h *Handler) register() {
	m := h.mux
	h.authn.Register(m)
	gen.RegisterMetadata(m)
	gen.RegisterODataService(m)
	p := &provider{Handler: h}
	gen.RegisterServiceRoot(m, p)
	gen.RegisterChassisCollection(m, p)
	gen.RegisterChassis(m, p)
	gen.RegisterComputerSystemCollection(m, p)
	gen.RegisterComputerSystem(m, p)
	gen.RegisterResetComputerSystem(m, p)
	gen.RegisterManagerCollection(m, p)
	gen.RegisterManager(m, p)
	if h.cfg.Restart != nil {
		gen.RegisterResetManager(m, p)
	}
	gen.RegisterManagerNetworkProtocol(m, p)
	gen.RegisterThermalSubsystem(m, p)
	gen.RegisterPowerSubsystem(m, p)
	gen.RegisterSensorCollection(m, p)
	gen.RegisterSensor(m, p)
	gen.RegisterFanCollection(m, p)
	gen.RegisterFan(m, p)
	gen.RegisterControlCollection(m, p)
	gen.RegisterEnvironmentMetrics(m, p)
	gen.RegisterEthernetInterfaceCollection(m, p)
	gen.RegisterEthernetInterface(m, p)
	gen.RegisterLogServiceCollection(m, p)
	gen.RegisterLogService(m, p)
	gen.RegisterClearLogLogService(m, p)
	gen.RegisterLogEntryCollection(m, p)
	gen.RegisterLogEntry(m, p)
	tasks := task.New()
	tasks.Register(m)
	update.New(p, tasks).Register(m)
	h.handler = h.authn.Handler(m)
}
