// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package config

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"src.kyanite.computer/core/cfgstore"
)

// Setting names, as an operator types them.
const (
	SettingHostname = "hostname"
	SettingMgmtIP   = "mgmt_ip"
	SettingMgmtMAC  = "mgmt_mac"
	// SettingMgmtIface is the port that carries the management address, one
	// of [Defaults.MgmtInterfaces]. Platforms read it once at boot.
	SettingMgmtIface = "mgmt_iface"
	// SettingPanelButtons is whether the buttons of the front panel do
	// something, for boards with [Defaults.PanelButtons]. It is read once at
	// boot.
	SettingPanelButtons = "panel_buttons"
	// SettingPowerRestore is what happens to the host after a power loss.
	SettingPowerRestore = "power_restore"
	// SettingPowerOnDelay is how many seconds to wait before that.
	SettingPowerOnDelay = "power_on_delay"
)

// The values of [SettingPowerRestore].
const (
	RestoreOff  = "always-off"
	RestoreOn   = "always-on"
	RestoreLast = "last-state"
)

// maxPowerOnDelay is the largest [SettingPowerOnDelay], in seconds.
const maxPowerOnDelay = 600

// The values of [SettingPanelButtons].
const (
	PanelEnabled  = "enabled"
	PanelDisabled = "disabled"
)

// Errors returned by [Editor].
var (
	// ErrUnknownSetting reports a setting name the configuration does not have.
	ErrUnknownSetting = errors.New("config: unknown setting")
	// ErrInvalidValue reports a value the setting does not take.
	ErrInvalidValue = errors.New("config: invalid value")
)

// setting describes one setting of the system configuration.
type setting struct {
	name string
	key  string // key in the store
	// canon checks a value and returns it in the form that is stored.
	canon func(*Manager, string) (string, error)
	get   func(*Manager) string
}

var settings = []setting{
	{SettingHostname, "sys.hostname", plain(canonHostname), (*Manager).Hostname},
	{SettingMgmtIP, "sys.mgmt_ip", plain(canonPrefix), func(m *Manager) string { return m.MgmtIP().String() }},
	{SettingMgmtMAC, "sys.mgmt_mac", plain(canonMAC), func(m *Manager) string { return macString(m.MgmtMAC()) }},
	{SettingMgmtIface, "sys.mgmt_iface", canonIface, (*Manager).MgmtInterface},
	{SettingPanelButtons, "host.panel_buttons", canonPanel, (*Manager).PanelButtons},
	{SettingPowerRestore, "host.power_restore", canonRestore, (*Manager).PowerRestore},
	{SettingPowerOnDelay, "host.power_on_delay", canonDelay, func(m *Manager) string {
		return strconv.Itoa(int(m.PowerOnDelay() / time.Second))
	}},
}

// Settings returns the names of the settings, in the order they are saved.
func Settings() []string {
	names := make([]string, len(settings))
	for i, s := range settings {
		names[i] = s.name
	}
	return names
}

func lookup(name string) (setting, error) {
	for _, s := range settings {
		if s.name == name {
			return s, nil
		}
	}
	return setting{}, fmt.Errorf("%w %q (have %s)", ErrUnknownSetting, name, strings.Join(Settings(), ", "))
}

// Hostnames are one or more labels of letters, digits and hyphens that do not
// start or end with a hyphen (RFC 1123), at most 63 characters each and 253
// in all.
const (
	maxLabel    = 63
	maxHostname = 253
)

// plain adapts a check that needs nothing from the platform.
func plain(f func(string) (string, error)) func(*Manager, string) (string, error) {
	return func(_ *Manager, v string) (string, error) { return f(v) }
}

// canonIface accepts only the interface names the platform declared, because
// a name it does not know would only show at the next boot.
func canonIface(m *Manager, v string) (string, error) {
	v = strings.ToLower(v)
	if slices.Contains(m.def.MgmtInterfaces, v) {
		return v, nil
	}
	if len(m.def.MgmtInterfaces) == 0 {
		return "", fmt.Errorf("%w: this platform has a single management interface", ErrInvalidValue)
	}
	return "", fmt.Errorf("%w: %q is not one of %s", ErrInvalidValue, v, strings.Join(m.def.MgmtInterfaces, ", "))
}

func canonPanel(m *Manager, v string) (string, error) {
	switch {
	case !m.def.PanelButtons:
		return "", fmt.Errorf("%w: this board does not handle the buttons of its front panel", ErrInvalidValue)
	case v != PanelEnabled && v != PanelDisabled:
		return "", fmt.Errorf("%w: %s or %s", ErrInvalidValue, PanelEnabled, PanelDisabled)
	}
	return v, nil
}

var errNoHost = fmt.Errorf("%w: this BMC has no host", ErrInvalidValue)

func canonRestore(m *Manager, v string) (string, error) {
	switch {
	case !m.def.Host:
		return "", errNoHost
	case v != RestoreOff && v != RestoreOn && v != RestoreLast:
		return "", fmt.Errorf("%w: %s, %s or %s", ErrInvalidValue, RestoreOff, RestoreOn, RestoreLast)
	}
	return v, nil
}

func canonDelay(m *Manager, v string) (string, error) {
	n, err := strconv.Atoi(v)
	switch {
	case !m.def.Host:
		return "", errNoHost
	case err != nil || n < 0 || n > maxPowerOnDelay:
		return "", fmt.Errorf("%w: seconds, 0 to %d", ErrInvalidValue, maxPowerOnDelay)
	}
	return strconv.Itoa(n), nil
}

func canonHostname(v string) (string, error) {
	v = strings.ToLower(v)
	if v == "" || len(v) > maxHostname {
		return "", fmt.Errorf("%w: a hostname has 1 to %d characters", ErrInvalidValue, maxHostname)
	}
	for label := range strings.SplitSeq(v, ".") {
		if label == "" || len(label) > maxLabel || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("%w: %q is not a hostname label", ErrInvalidValue, label)
		}
		for _, c := range label {
			if c != '-' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
				return "", fmt.Errorf("%w: %q is not a hostname label", ErrInvalidValue, label)
			}
		}
	}
	return v, nil
}

func canonPrefix(v string) (string, error) {
	p, err := netip.ParsePrefix(v)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidValue, err)
	}
	if !UsableStatic(p) {
		return "", fmt.Errorf("%w: %s is not an IPv4 address with a prefix of at most /30", ErrInvalidValue, p)
	}
	a := p.Addr()
	if a.IsUnspecified() || a.IsMulticast() || a.IsLoopback() {
		return "", fmt.Errorf("%w: %s is not a unicast interface address", ErrInvalidValue, p)
	}
	return p.String(), nil
}

func canonMAC(v string) (string, error) {
	mac, err := parseMACString(strings.ToLower(v))
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidValue, err)
	}
	if mac[0]&1 != 0 || mac == ([6]byte{}) {
		return "", fmt.Errorf("%w: %s is not a station address", ErrInvalidValue, v)
	}
	return macString(mac), nil
}

// Source tells where a setting's value comes from.
type Source string

// The sources of a value.
const (
	// FromDefault is the factory default of the board.
	FromDefault Source = "default"
	// FromStore is a value saved in the store.
	FromStore Source = "saved"
	// FromPending is a value set but not saved yet.
	FromPending Source = "pending"
)

// Value is a setting as the operator sees it.
type Value struct {
	Name   string
	Value  string
	Source Source
	// Removal is set for a pending change that returns the setting to its default.
	Removal bool
}

// Editor stages changes to the system configuration and saves them together,
// so that a half-typed change does not reach the store, or the network, one
// setting at a time. It is safe for concurrent use.
type Editor struct {
	m *Manager

	mu      sync.Mutex
	pending map[string]*string // nil: back to the default
}

// NewEditor returns an Editor for the configuration, with nothing staged.
func (m *Manager) NewEditor() *Editor {
	return &Editor{m: m, pending: make(map[string]*string)}
}

// stored reports whether the store holds a value for the setting.
func (m *Manager) stored(s setting) bool {
	_, err := m.store.Get(s.key)
	return err == nil
}

// Get returns the value of a setting: the staged one, or what the
// configuration says now.
func (e *Editor) Get(name string) (Value, error) {
	s, err := lookup(name)
	if err != nil {
		return Value{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.value(s), nil
}

func (e *Editor) value(s setting) Value {
	if v, ok := e.pending[s.name]; ok {
		if v == nil {
			return Value{Name: s.name, Value: e.defaultValue(s), Source: FromPending, Removal: true}
		}
		return Value{Name: s.name, Value: *v, Source: FromPending}
	}
	src := FromDefault
	if e.m.stored(s) {
		src = FromStore
	}
	return Value{Name: s.name, Value: s.get(e.m), Source: src}
}

// defaultValue is the value a setting has once its stored value is gone.
func (e *Editor) defaultValue(s setting) string {
	switch s.name {
	case SettingHostname:
		return e.m.def.Hostname
	case SettingMgmtIP:
		return e.m.def.MgmtIP.String()
	case SettingMgmtIface:
		return e.m.def.MgmtInterface
	case SettingPanelButtons:
		return PanelEnabled
	case SettingPowerRestore:
		return RestoreOff
	case SettingPowerOnDelay:
		return "0"
	default:
		return macString(e.m.def.MgmtMAC)
	}
}

// All returns every setting.
func (e *Editor) All() []Value {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Value, len(settings))
	for i, s := range settings {
		out[i] = e.value(s)
	}
	return out
}

// Set stages a new value, which it checks first.
func (e *Editor) Set(name, value string) error {
	s, err := lookup(name)
	if err != nil {
		return err
	}
	canon, err := s.canon(e.m, value)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.pending[name] = &canon
	return nil
}

// Unset stages the removal of a saved value, which returns the setting to its
// default.
func (e *Editor) Unset(name string) error {
	if _, err := lookup(name); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.pending[name] = nil
	return nil
}

// Discard drops what is staged.
func (e *Editor) Discard() {
	e.mu.Lock()
	defer e.mu.Unlock()
	clear(e.pending)
}

// Pending returns the staged settings, in the order they are saved.
func (e *Editor) Pending() []Value {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Value
	for _, s := range settings {
		if _, ok := e.pending[s.name]; ok {
			out = append(out, e.value(s))
		}
	}
	return out
}

// Save writes the staged settings to the store, one record each, and returns
// the names it saved. A setting is saved when its value changed; one that
// already has the value is left alone, so that a repeated save does not use
// up flash. On an error the settings saved so far are not staged any more and
// the rest are.
func (e *Editor) Save() ([]string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var saved []string
	for _, s := range settings {
		v, ok := e.pending[s.name]
		if !ok {
			continue
		}
		changed, err := e.m.apply(s, v)
		if err != nil {
			return saved, fmt.Errorf("config: save %s: %w", s.name, err)
		}
		delete(e.pending, s.name)
		if changed {
			saved = append(saved, s.name)
		}
	}
	return saved, nil
}

// apply stores or removes one setting, and reports whether the store changed.
func (m *Manager) apply(s setting, v *string) (bool, error) {
	cur, err := m.store.Get(s.key)
	switch {
	case v == nil && errors.Is(err, cfgstore.ErrNotFound):
		return false, nil
	case v == nil:
		return true, m.store.Delete(s.key)
	case err == nil && string(cur) == *v:
		return false, nil
	}
	return true, m.setString(s.key, *v)
}
