// Package config implements typed configuration management for a Kyanite BMC,
// built on top of core/cfgstore (Scree-backed KV).
//
// # Storage
//
// All values are stored as UTF-8 strings in the KV store. Structured types (IP
// addresses, MAC) are encoded as simple colon/slash-separated strings — no
// JSON, to keep code size minimal.
//
// Keys use a dotted namespace:
//
//	sys.hostname          string
//	sys.mgmt_ip           CIDR string, e.g. "192.168.0.2/24"
//	sys.mgmt_mac          hex string, e.g. "02:00:00:00:00:02"
//	sys.mgmt_iface        port carrying the management address, a name the
//	                      platform defines, e.g. "dedicated"
//	sys.redfish           "on" or "off": Redfish over HTTPS, on by default
//	sys.webui             "on" or "off": the web UI, off by default
//	host.panel_buttons    "enabled" or "disabled": whether the buttons of the
//	                      front panel do something, enabled by default
//	host.power_restore    "always-off", "always-on" or "last-state": what happens
//	                      to the host after a power loss, always-off by default,
//	                      which leaves it to the firmware of the host
//	host.power_on_delay   seconds to wait before that, none by default
//	host.was_on           "yes" or "no": the host before a power loss
//
// # Defaults
//
// If a key is absent (or corrupt) in the store, the accessor returns the
// corresponding field from the [Defaults] the platform target supplied to
// [New]. A freshly erased flash partition therefore yields a valid, working
// configuration. The package is platform-neutral: the concrete factory identity
// (hostname, mgmt IP, MAC) lives with the hardware target, not here.
//
// This mirrors vein's pkg/config: the same default-struct + normalize + inject
// model, so both device runtimes share one configuration idiom.
package config

import (
	"fmt"
	"log/slog"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"src.kyanite.computer/core/cfgstore"
)

// Defaults holds the factory-default system configuration a platform target
// supplies to [New]. These are the values returned when the corresponding key
// is absent in the store. Unset fields are filled from [DefaultDefaults] by
// [Normalize], which New calls automatically.
type Defaults struct {
	// Hostname is the factory-default BMC hostname.
	Hostname string
	// MgmtIP is the factory-default management IP prefix (address + length).
	MgmtIP netip.Prefix
	// MgmtMAC is the factory-default management-port MAC address.
	MgmtMAC [6]byte
	// MgmtInterface names the port that carries the management address. The
	// platform defines the names; "dedicated" is the default.
	MgmtInterface string
	// MgmtInterfaces lists the names the platform accepts for the setting;
	// empty if it has a single management interface.
	MgmtInterfaces []string
	// RedfishOff is the factory opt-out of Redfish: the zero value leaves it
	// on, which opens HTTPS once an administrator exists and the network has
	// an address.
	RedfishOff bool
	// WebUIOn offers the web UI from the factory, under the same conditions.
	WebUIOn bool
	// Host says that the BMC has a host, whose settings are refused otherwise.
	Host bool
	// PanelButtons says that the BMC can disable the buttons of the front
	// panel. Without it the setting is refused.
	PanelButtons bool
}

// DefaultDefaults returns the generic, platform-neutral factory defaults used
// to fill any field a target leaves unset. Targets override the fields that
// identify their hardware.
func DefaultDefaults() Defaults {
	return Defaults{
		Hostname: "bmc",
		MgmtIP:   netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 168, 0, 2}), 24),
		MgmtMAC:  [6]byte{0x02, 0x00, 0x00, 0x00, 0x00, 0x02},

		MgmtInterface: "dedicated",
	}
}

// Normalize fills unset fields from [DefaultDefaults]. A zero MgmtMAC and an
// MgmtIP that is no [UsableStatic] are treated as unset.
func (d *Defaults) Normalize() {
	def := DefaultDefaults()
	if d.Hostname == "" {
		d.Hostname = def.Hostname
	}
	if !UsableStatic(d.MgmtIP) {
		d.MgmtIP = def.MgmtIP
	}
	if d.MgmtMAC == ([6]byte{}) {
		d.MgmtMAC = def.MgmtMAC
	}
	if d.MgmtInterface == "" {
		d.MgmtInterface = def.MgmtInterface
	}
}

// Manager wraps a cfgstore.Store to provide typed config access, returning
// platform-supplied defaults for absent keys.
type Manager struct {
	store *cfgstore.Store
	def   Defaults
	// redfish and webUI are choices the store refused, which hold until a
	// restart.
	redfish, webUI atomic.Pointer[bool]
}

// New creates a Config Manager backed by the given cfgstore Store, using def as
// the factory defaults for absent keys. Unset fields in def are filled from
// [DefaultDefaults].
func New(store *cfgstore.Store, def Defaults) *Manager {
	def.Normalize()
	m := &Manager{store: store, def: def}
	if s := m.getString("sys.mgmt_ip", ""); s != "" {
		if p, err := netip.ParsePrefix(s); err != nil || !UsableStatic(p) {
			slog.Warn("config: the stored mgmt_ip is not usable, the default applies", "stored", s, "default", def.MgmtIP)
		}
	}
	return m
}

// UsableStatic reports whether p can be the static address of the management
// port: the network stack takes IPv4 only, and an address needs a network with
// at least one other host.
func UsableStatic(p netip.Prefix) bool {
	return p.IsValid() && p.Addr().Is4() && p.Bits() <= 30
}

// --- System config ----------------------------------------------------------

// Hostname returns the configured hostname.
func (m *Manager) Hostname() string {
	return m.getString("sys.hostname", m.def.Hostname)
}

// SetHostname sets the BMC hostname.
func (m *Manager) SetHostname(name string) error {
	return m.setString("sys.hostname", name)
}

// MgmtIP returns the management IP prefix (e.g. "192.168.0.2/24"). Returns the
// default if not configured, or if what is stored is no [UsableStatic]: the
// management port does not start with such an address.
func (m *Manager) MgmtIP() netip.Prefix {
	s := m.getString("sys.mgmt_ip", m.def.MgmtIP.String())
	p, err := netip.ParsePrefix(s)
	if err != nil || !UsableStatic(p) {
		return m.def.MgmtIP
	}
	return p
}

// SetMgmtIP stores the management IP prefix.
func (m *Manager) SetMgmtIP(prefix netip.Prefix) error {
	return m.setString("sys.mgmt_ip", prefix.String())
}

// MgmtMAC returns the management-port MAC address.
func (m *Manager) MgmtMAC() [6]byte {
	s := m.getString("sys.mgmt_mac", macString(m.def.MgmtMAC))
	mac, err := parseMACString(s)
	if err != nil {
		return m.def.MgmtMAC
	}
	return mac
}

// SetMgmtMAC stores the management MAC address.
func (m *Manager) SetMgmtMAC(mac [6]byte) error {
	return m.setString("sys.mgmt_mac", macString(mac))
}

// MgmtInterface returns the name of the port that carries the management
// address.
func (m *Manager) MgmtInterface() string {
	return m.getString("sys.mgmt_iface", m.def.MgmtInterface)
}

// SetMgmtInterface stores the name of the port that carries the management
// address. The caller checks that the platform knows the name.
func (m *Manager) SetMgmtInterface(name string) error {
	return m.setString("sys.mgmt_iface", name)
}

// RedfishEnabled tells whether Redfish over HTTPS may be offered. It is on
// unless the platform's defaults, the store or a choice that could not be
// stored say "off".
func (m *Manager) RedfishEnabled() bool { return m.enabled(redfishKey, !m.def.RedfishOff, &m.redfish) }

// RedfishAtBoot tells whether Redfish may be offered after a restart. kept says
// whether the store survives one; the platform's default applies otherwise.
func (m *Manager) RedfishAtBoot(kept bool) bool {
	return m.atBoot(redfishKey, !m.def.RedfishOff, kept)
}

// SetRedfishEnabled stores the choice to offer Redfish or not. The choice holds
// until the next restart even when the store refuses it, which the error says:
// a flash that cannot be written must not keep an operator from closing a port.
func (m *Manager) SetRedfishEnabled(on bool) error { return m.setEnabled(redfishKey, on, &m.redfish) }

// PanelButtons returns [PanelEnabled] or [PanelDisabled].
func (m *Manager) PanelButtons() string {
	if m.def.PanelButtons && m.getString("host.panel_buttons", PanelEnabled) == PanelDisabled {
		return PanelDisabled
	}
	return PanelEnabled
}

// PowerRestore returns [RestoreOff], [RestoreOn] or [RestoreLast].
func (m *Manager) PowerRestore() string {
	if v := m.getString("host.power_restore", RestoreOff); m.def.Host && (v == RestoreOn || v == RestoreLast) {
		return v
	}
	return RestoreOff
}

// PowerOnDelay returns how long to wait before the host is switched on after a
// power loss.
func (m *Manager) PowerOnDelay() time.Duration {
	n, err := strconv.Atoi(m.getString("host.power_on_delay", "0"))
	if err != nil || n < 0 || n > maxPowerOnDelay {
		return 0
	}
	return time.Duration(n) * time.Second
}

const wasOnKey = "host.was_on"

// WasOn reports whether the host was on when [Manager.KeepOn] was called last.
func (m *Manager) WasOn() bool { return m.getString(wasOnKey, "no") == "yes" }

// KeepOn keeps whether the host is on, for after a power loss.
func (m *Manager) KeepOn(on bool) error {
	if on {
		return m.setString(wasOnKey, "yes")
	}
	return m.setString(wasOnKey, "no")
}

// WebUIEnabled tells whether the web UI may be offered, by the rules of
// [Manager.RedfishEnabled]. Without a choice it is as the platform's defaults
// say.
func (m *Manager) WebUIEnabled() bool { return m.enabled(webUIKey, m.def.WebUIOn, &m.webUI) }

// WebUIAtBoot is [Manager.RedfishAtBoot] for the web UI.
func (m *Manager) WebUIAtBoot(kept bool) bool { return m.atBoot(webUIKey, m.def.WebUIOn, kept) }

// SetWebUIEnabled is [Manager.SetRedfishEnabled] for the web UI.
func (m *Manager) SetWebUIEnabled(on bool) error { return m.setEnabled(webUIKey, on, &m.webUI) }

const (
	redfishKey = "sys.redfish"
	webUIKey   = "sys.webui"
)

func (m *Manager) enabled(key string, factory bool, unstored *atomic.Pointer[bool]) bool {
	if on := unstored.Load(); on != nil {
		return *on
	}
	return m.atBoot(key, factory, true)
}

func (m *Manager) atBoot(key string, factory, kept bool) bool {
	if !kept {
		return factory
	}
	switch m.getString(key, "") {
	case "on":
		return true
	case "off":
		return false
	}
	return factory
}

func (m *Manager) setEnabled(key string, on bool, unstored *atomic.Pointer[bool]) error {
	val := "off"
	if on {
		val = "on"
	}
	if err := m.setString(key, val); err != nil {
		unstored.Store(&on)
		return err
	}
	unstored.Store(nil)
	return nil
}

// SystemSummary returns a printable summary of the system configuration.
func (m *Manager) SystemSummary() string {
	return fmt.Sprintf("hostname=%s mgmt_ip=%s mac=%s mgmt_iface=%s",
		m.Hostname(), m.MgmtIP(), macString(m.MgmtMAC()), m.MgmtInterface())
}

// LogAttrs returns the system configuration as log attributes, the structured
// form of [Manager.SystemSummary].
func (m *Manager) LogAttrs() []slog.Attr {
	return []slog.Attr{
		slog.String("hostname", m.Hostname()),
		slog.String("mgmt_ip", m.MgmtIP().String()),
		slog.String("mac", macString(m.MgmtMAC())),
		slog.String("mgmt_iface", m.MgmtInterface()),
	}
}

// Store returns the underlying cfgstore.Store, for packages that persist their
// own keys.
func (m *Manager) Store() *cfgstore.Store {
	return m.store
}

// --- low-level helpers ------------------------------------------------------

func (m *Manager) getString(key, def string) string {
	v, err := m.store.Get(key)
	if err != nil {
		return def
	}
	return string(v)
}

func (m *Manager) setString(key, val string) error {
	return m.store.Set(key, []byte(val))
}

func macString(mac [6]byte) string {
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x",
		mac[0], mac[1], mac[2], mac[3], mac[4], mac[5])
}

func parseMACString(s string) ([6]byte, error) {
	var mac [6]byte
	parts := strings.Split(s, ":")
	if len(parts) != 6 {
		return mac, fmt.Errorf("config: invalid MAC %q", s)
	}
	for i, p := range parts {
		v, err := strconv.ParseUint(p, 16, 8)
		if err != nil {
			return mac, err
		}
		mac[i] = byte(v)
	}
	return mac, nil
}
