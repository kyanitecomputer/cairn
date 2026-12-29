// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
	"src.kyanite.computer/core/passhash"
	"src.kyanite.computer/redfish/auth"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

const password = "correct horse battery"

// fast is an argon2id cost that keeps the tests quick.
var fast = passhash.Config{Time: 1, MemoryKiB: 8}

type rig struct {
	board    *redfishtest.Board
	accounts *auth.Accounts
	h        *redfishbmc.Handler
}

func newRig(t *testing.T, edit func(*redfishbmc.Config)) *rig {
	t.Helper()
	hasher, err := passhash.New(fast)
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := auth.NewAccountsWith(&auth.Memory{}, hasher)
	if err != nil {
		t.Fatal(err)
	}
	for name, role := range map[string]string{"admin": auth.Administrator, "oper": auth.Operator, "reader": auth.ReadOnly} {
		if err := accounts.Create(name, password, role); err != nil {
			t.Fatal(err)
		}
	}
	board := redfishtest.New()
	cfg := board.Config()
	if edit != nil {
		edit(&cfg)
	}
	h, err := redfishbmc.New(cfg, accounts)
	if err != nil {
		t.Fatal(err)
	}
	return &rig{board, accounts, h}
}

// do sends a request as user, or without credentials for "".
func (r *rig) do(user, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if user != "" {
		req.SetBasicAuth(user, password)
	}
	w := httptest.NewRecorder()
	r.h.ServeHTTP(w, req)
	return w
}

func (r *rig) get(t *testing.T, user, path string) map[string]any {
	t.Helper()
	w := r.do(user, http.MethodGet, path, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s as %q = %d: %s", path, user, w.Code, w.Body)
	}
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("GET %s: %v: %s", path, err, w.Body)
	}
	return m
}

func TestAccess(t *testing.T) {
	r := newRig(t, nil)
	tests := []struct {
		name, user, method, path string
		want                     int
	}{
		{"service root is public", "", "GET", "/redfish/v1", 200},
		{"odata is public", "", "GET", "/redfish/v1/odata", 200},
		{"metadata is public", "", "GET", "/redfish/v1/$metadata", 200},
		{"chassis needs a login", "", "GET", "/redfish/v1/Chassis/1", 401},
		{"collections need a login", "", "GET", "/redfish/v1/Managers", 401},
		{"accounts need a login", "", "GET", "/redfish/v1/AccountService/Accounts", 401},
		{"logs need a login", "", "GET", "/redfish/v1/Managers/bmc/LogServices/Log/Entries", 401},
		{"read-only reads the chassis", "reader", "GET", "/redfish/v1/Chassis/1", 200},
		{"read-only cannot clear the log", "reader", "POST", "/redfish/v1/Managers/bmc/LogServices/Log/Actions/LogService.ClearLog", 403},
		{"read-only cannot restart", "reader", "POST", "/redfish/v1/Managers/bmc/Actions/Manager.Reset", 403},
		{"operator cannot restart the manager", "oper", "POST", "/redfish/v1/Managers/bmc/Actions/Manager.Reset", 403},
		{"unknown chassis", "admin", "GET", "/redfish/v1/Chassis/2", 404},
		{"unknown manager", "admin", "GET", "/redfish/v1/Managers/other", 404},
		{"unknown log", "admin", "GET", "/redfish/v1/Managers/bmc/LogServices/Other", 404},
		{"unknown interface", "admin", "GET", "/redfish/v1/Managers/bmc/EthernetInterfaces/eth9", 404},
		{"unknown log entry", "admin", "GET", "/redfish/v1/Managers/bmc/LogServices/Log/Entries/99", 404},
		{"log entry that is no number", "admin", "GET", "/redfish/v1/Managers/bmc/LogServices/Log/Entries/x", 404},
		{"wrong password", "nobody", "GET", "/redfish/v1/Chassis/1", 401},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if w := r.do(tt.user, tt.method, tt.path, ""); w.Code != tt.want {
				t.Errorf("%s %s as %q = %d, want %d: %s", tt.method, tt.path, tt.user, w.Code, tt.want, w.Body)
			}
		})
	}
}

func TestResources(t *testing.T) {
	r := newRig(t, nil)
	tests := []struct {
		path string
		want map[string]any
	}{
		{"/redfish/v1/Chassis/1", map[string]any{
			"Manufacturer": "Gigabyte", "Model": "MJ11-EC1", "PartNumber": "9MJ11EC1NR-00",
			"SerialNumber": "SN-FAKE-0001", "AssetTag": "rack-7", "ChassisType": "Other",
		}},
		{"/redfish/v1/Systems/1", map[string]any{
			"Manufacturer": "Gigabyte", "Model": "MJ11-EC1", "SerialNumber": "SN-FAKE-0001", "SystemType": "Physical",
		}},
		{"/redfish/v1/Managers/bmc", map[string]any{
			"ManagerType": "BMC", "FirmwareVersion": "0123456789ab", "Model": "Cairn",
		}},
		{"/redfish/v1/Managers/bmc/NetworkProtocol", map[string]any{"HostName": "mj11-ec1-bmc", "FQDN": "mj11-ec1-bmc"}},
		{"/redfish/v1/UpdateService/FirmwareInventory/bmc", map[string]any{"Version": "0123456789ab", "Updateable": false}},
		{"/redfish/v1/UpdateService/SoftwareInventory/core", map[string]any{"Version": "fedcba987654"}},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			got := r.get(t, "reader", tt.path)
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("%s = %v, want %v", k, got[k], v)
				}
			}
		})
	}
}

// TestEthernetInterfaceClaims: the BMC does not know whether the speed is
// negotiated. The rest is what OCP Baseline requires.
func TestEthernetInterfaceClaims(t *testing.T) {
	e := newRig(t, nil).get(t, "reader", "/redfish/v1/Managers/bmc/EthernetInterfaces/eth0")
	if v, ok := e["AutoNeg"]; ok {
		t.Errorf("AutoNeg = %v", v)
	}
	if e["InterfaceEnabled"] != true || e["FQDN"] != "mj11-ec1-bmc" {
		t.Errorf("InterfaceEnabled = %v, FQDN = %v", e["InterfaceEnabled"], e["FQDN"])
	}
}

// TestPower: an unknown power state is left out, not made up.
func TestPower(t *testing.T) {
	tests := []struct {
		name  string
		power v1.PowerState
		want  any
	}{
		{"unknown", v1.PowerState_POWER_STATE_UNSPECIFIED, nil},
		{"on", v1.PowerState_POWER_STATE_ON, "On"},
		{"off", v1.PowerState_POWER_STATE_OFF, "Off"},
		{"on its way", v1.PowerState_POWER_STATE_POWERING_ON, "PoweringOn"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, nil)
			r.board.States.SetHost(tt.power)
			for _, p := range []string{"/redfish/v1/Systems/1", "/redfish/v1/Chassis/1"} {
				if got := r.get(t, "reader", p)["PowerState"]; got != tt.want {
					t.Errorf("%s PowerState = %v, want %v", p, got, tt.want)
				}
			}
			if _, ok := r.get(t, "reader", "/redfish/v1/Systems/1")["Status"]; ok != (tt.want != nil) {
				t.Errorf("the system has a Status: %v, with power %v", ok, tt.want)
			}
		})
	}
}

const systemReset = "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset"

// TestResetsOffered: the system offers what its host can do, which may be
// nothing.
func TestResetsOffered(t *testing.T) {
	r := newRig(t, nil)
	r.board.States.SetHost(v1.PowerState_POWER_STATE_ON)
	if a, ok := r.get(t, "admin", "/redfish/v1/Systems/1")["Actions"]; ok {
		t.Errorf("a host that can only be watched offers %v", a)
	}
	r.board.States.SetHost(v1.PowerState_POWER_STATE_ON, v1.ResetType_RESET_TYPE_NMI, v1.ResetType_RESET_TYPE_ON, v1.ResetType_RESET_TYPE_FORCE_RESTART)
	reset := object(t, object(t, r.get(t, "admin", "/redfish/v1/Systems/1"), "Actions"), "#ComputerSystem.Reset")
	if got := reset["ResetType@Redfish.AllowableValues"]; reset["target"] != systemReset || !reflect.DeepEqual(got, []any{"On", "ForceRestart", "Nmi"}) {
		t.Errorf("Reset = %v", reset)
	}
}

func TestSystemReset(t *testing.T) {
	for body, want := range map[string]struct {
		code   int
		action bmcdev.PowerAction // 0 if nothing is asked for
	}{
		`{"ResetType":"On"}`:               {204, bmcdev.ActionOn},
		`{"ResetType":"GracefulShutdown"}`: {204, bmcdev.ActionGracefulOff},
		`{"ResetType":"ForceOff"}`:         {204, bmcdev.ActionForceOff},
		`{"ResetType":"ForceRestart"}`:     {204, bmcdev.ActionReset},
		`{"ResetType":"PowerCycle"}`:       {204, bmcdev.ActionCycle},
		`{"ResetType":"Nmi"}`:              {204, bmcdev.ActionNMI},
		`{"ResetType":"PushPowerButton"}`:  {400, 0},
		`{"ResetType":"Dance"}`:            {400, 0},
		`{}`:                               {400, 0},
	} {
		r := newRig(t, nil)
		if w := r.do("oper", "POST", systemReset, body); w.Code != want.code {
			t.Errorf("%s = %d, want %d: %s", body, w.Code, want.code, w.Body)
		}
		var asked []bmcdev.PowerRequest
		if want.action != 0 {
			asked = []bmcdev.PowerRequest{{Action: want.action, Actor: "oper", Source: "redfish"}}
		}
		if got := r.board.States.Asked(); !slices.Equal(got, asked) {
			t.Errorf("%s asked for %v, want %v", body, got, asked)
		}
	}
	r := newRig(t, nil)
	if w := r.do("reader", "POST", systemReset, `{"ResetType":"ForceOff"}`); w.Code != http.StatusForbidden || r.board.States.Asked() != nil {
		t.Errorf("a reader switched the host: %d", w.Code)
	}
}

func TestSystemResetRefused(t *testing.T) {
	for err, want := range map[error]struct {
		code    int
		message string
	}{
		bmcdev.ErrPowerUnsupported: {400, "ActionParameterValueFormatError"},
		bmcdev.ErrPowerState:       {409, "ResourceInStandby"},
		bmcdev.ErrPowerBusy:        {503, "ServiceTemporarilyUnavailable"},
		errors.New("stuck"):        {500, "InternalError"},
	} {
		r := newRig(t, nil)
		r.board.States.Refuse(err)
		w := r.do("admin", "POST", systemReset, `{"ResetType":"ForceRestart"}`)
		if w.Code != want.code || !strings.Contains(w.Body.String(), want.message) {
			t.Errorf("%v: %d %s", err, w.Code, w.Body)
		}
		if again := w.Header().Get("Retry-After"); (again != "") != (want.code == 503) {
			t.Errorf("%v: Retry-After %q", err, again)
		}
	}
}

func TestEthernetInterface(t *testing.T) {
	r := newRig(t, nil)
	e := r.get(t, "reader", "/redfish/v1/Managers/bmc/EthernetInterfaces/eth0")
	if e["MACAddress"] != "02:00:00:12:34:56" || e["LinkStatus"] != "LinkUp" || e["SpeedMbps"] != float64(1000) {
		t.Errorf("link: %v", e)
	}
	v4 := e["IPv4Addresses"].([]any)[0].(map[string]any)
	if v4["Address"] != "10.0.2.15" || v4["SubnetMask"] != "255.255.255.0" || v4["AddressOrigin"] != "DHCP" || v4["Gateway"] != "10.0.2.2" {
		t.Errorf("IPv4Addresses: %v", v4)
	}
	dhcp := e["DHCPv4"].(map[string]any)
	if dhcp["DHCPEnabled"] != true || dhcp["FallbackAddress"] != "Static" {
		t.Errorf("DHCPv4: %v", dhcp)
	}
	static := e["IPv4StaticAddresses"].([]any)[0].(map[string]any)
	if static["Address"] != "192.168.0.2" || static["SubnetMask"] != "255.255.255.0" {
		t.Errorf("IPv4StaticAddresses: %v", static)
	}
	if ns := e["NameServers"].([]any); len(ns) != 1 || ns[0] != "10.0.2.3" {
		t.Errorf("NameServers: %v", ns)
	}

	// The link goes down, and the address becomes the static fallback.
	p := &r.board.Net.Ports[0]
	p.Up, p.Origin, p.DHCP = false, redfishbmc.OriginStatic, false
	p.Address, p.Gateway, p.DNS = p.Fallback, netip.Addr{}, nil
	e = r.get(t, "reader", "/redfish/v1/Managers/bmc/EthernetInterfaces/eth0")
	if e["LinkStatus"] != "LinkDown" {
		t.Errorf("LinkStatus = %v", e["LinkStatus"])
	}
	if _, ok := e["SpeedMbps"]; ok {
		t.Error("a link that is down has a speed")
	}
	if got := e["IPv4Addresses"].([]any)[0].(map[string]any)["AddressOrigin"]; got != "Static" {
		t.Errorf("AddressOrigin = %v", got)
	}
	if got := e["DHCPv4"].(map[string]any)["DHCPEnabled"]; got != false {
		t.Errorf("DHCPEnabled = %v", got)
	}

	// The stack has IPv4 only. An IPv6 address is left out.
	p.Address, p.Fallback = netip.MustParsePrefix("2001:db8::1/64"), netip.MustParsePrefix("2001:db8::2/64")
	e = r.get(t, "reader", "/redfish/v1/Managers/bmc/EthernetInterfaces/eth0")
	if _, ok := e["IPv4StaticAddresses"]; ok || len(e["IPv4Addresses"].([]any)) != 0 {
		t.Errorf("IPv6 addresses in %v", e)
	}

	// No address at all.
	p.Address, p.Origin = netip.Prefix{}, redfishbmc.OriginNone
	e = r.get(t, "reader", "/redfish/v1/Managers/bmc/EthernetInterfaces/eth0")
	if got := e["IPv4Addresses"].([]any); len(got) != 0 {
		t.Errorf("IPv4Addresses = %v without an address", got)
	}
}

func TestLogs(t *testing.T) {
	r := newRig(t, nil)
	svc := r.get(t, "reader", "/redfish/v1/Managers/bmc/LogServices/Log")
	if svc["Persistency"] != false || !strings.Contains(svc["Description"].(string), "RAM") {
		t.Errorf("the log service does not say that it is RAM: %v", svc)
	}
	entries := r.get(t, "reader", "/redfish/v1/Managers/bmc/LogServices/Log/Entries")["Members"].([]any)
	var sev, msgs []string
	for _, e := range entries {
		m := e.(map[string]any)
		sev = append(sev, m["Severity"].(string))
		msgs = append(msgs, m["Message"].(string))
	}
	if strings.Join(sev, ",") != "OK,Warning,Critical" || msgs[0] != "telemetry ready" {
		t.Errorf("entries: %v %v", sev, msgs)
	}
	first := r.get(t, "reader", "/redfish/v1/Managers/bmc/LogServices/Log/Entries/1")
	if first["Created"] != "2026-12-18T09:30:00Z" || first["Originator"] != "boot" || first["EntryType"] != "Event" {
		t.Errorf("entry 1: %v", first)
	}

	const clearLog = "/redfish/v1/Managers/bmc/LogServices/Log/Actions/LogService.ClearLog"
	if w := r.do("oper", "POST", clearLog, `{}`); w.Code != 403 {
		t.Fatalf("ClearLog as an operator = %d, want 403: the log is the manager's", w.Code)
	}
	if w := r.do("admin", "POST", clearLog, `{}`); w.Code != 204 {
		t.Fatalf("ClearLog = %d: %s", w.Code, w.Body)
	}
	if got := r.get(t, "reader", "/redfish/v1/Managers/bmc/LogServices/Log/Entries")["Members"].([]any); len(got) != 0 {
		t.Errorf("%d entries after ClearLog", len(got))
	}
}

func TestReadOnly(t *testing.T) {
	r := newRig(t, nil)
	tests := []struct {
		name, path, body string
		want             int
	}{
		{"asset tag", "/redfish/v1/Chassis/1", `{"AssetTag":"x"}`, 400},
		{"address generation", "/redfish/v1/Managers/bmc/NetworkProtocol", `{"IPv6AddressGenerationMode":"Fixed"}`, 400},
		{"interface", "/redfish/v1/Managers/bmc/EthernetInterfaces/eth0", `{"HostName":"x"}`, 400},
		{"system", "/redfish/v1/Systems/1", `{"AssetTag":"x"}`, 400},
		{"manager", "/redfish/v1/Managers/bmc", `{"ServiceIdentification":"x"}`, 400},
		{"nothing to change", "/redfish/v1/Chassis/1", `{}`, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := r.do("admin", "PATCH", tt.path, tt.body)
			if w.Code != tt.want {
				t.Fatalf("PATCH = %d, want %d: %s", w.Code, tt.want, w.Body)
			}
			if tt.want == 400 && !strings.Contains(w.Body.String(), "PropertyNotWritable") {
				t.Errorf("error is not PropertyNotWritable: %s", w.Body)
			}
		})
	}
	if got := r.get(t, "admin", "/redfish/v1/Chassis/1")["AssetTag"]; got != "rack-7" {
		t.Errorf("AssetTag = %v after refused PATCH", got)
	}
}

func TestManagerReset(t *testing.T) {
	const reset = "/redfish/v1/Managers/bmc/Actions/Manager.Reset"
	tests := []struct {
		name, body string
		code       int
		restarts   bool
	}{
		{"force restart", `{"ResetType":"ForceRestart"}`, 204, true},
		{"graceful restart", `{"ResetType":"GracefulRestart"}`, 204, true},
		{"default is a graceful restart", `{}`, 204, true},
		{"power off is not offered", `{"ResetType":"ForceOff"}`, 400, false},
		{"unknown type", `{"ResetType":"Dance"}`, 400, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, nil)
				w := r.do("admin", "POST", reset, tt.body)
				if w.Code != tt.code {
					t.Fatalf("Reset = %d, want %d: %s", w.Code, tt.code, w.Body)
				}
				// The response is out before the BMC goes down.
				synctest.Wait()
				if len(r.board.Restarts) != 0 {
					t.Fatal("restarted before the delay")
				}
				time.Sleep(redfishbmc.DefaultRestartDelay)
				synctest.Wait()
				if got := len(r.board.Restarts) == 1; got != tt.restarts {
					t.Errorf("restarted = %v, want %v", got, tt.restarts)
				}
			})
		})
	}
}

// slowWriter is a client that takes a minute to read the response.
type slowWriter struct {
	*httptest.ResponseRecorder
	sent time.Time
}

func (w *slowWriter) FlushError() error {
	time.Sleep(time.Minute)
	w.sent = time.Now()
	return nil
}

// TestManagerResetSlowClient: the restart waits for the response, however long
// that takes to send.
func TestManagerResetSlowClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var restarted time.Time
		r := newRig(t, func(c *redfishbmc.Config) { c.Restart = func(string) { restarted = time.Now() } })
		req := httptest.NewRequest(http.MethodPost, "/redfish/v1/Managers/bmc/Actions/Manager.Reset", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.SetBasicAuth("admin", password)
		w := &slowWriter{ResponseRecorder: httptest.NewRecorder()}
		r.h.ServeHTTP(w, req)
		time.Sleep(time.Hour)
		synctest.Wait()
		if w.sent.IsZero() || restarted.Sub(w.sent) != redfishbmc.DefaultRestartDelay {
			t.Errorf("response sent at %v, restarted at %v", w.sent, restarted)
		}
	})
}

func TestManagerResetNotOffered(t *testing.T) {
	r := newRig(t, func(c *redfishbmc.Config) { c.Restart = nil })
	if _, ok := r.get(t, "admin", "/redfish/v1/Managers/bmc")["Actions"]; ok {
		t.Error("the manager advertises a reset without a restart function")
	}
}

func TestNoHostNoSystem(t *testing.T) {
	r := newRig(t, func(c *redfishbmc.Config) { c.Host = false })
	if m := r.get(t, "admin", "/redfish/v1/Systems")["Members"].([]any); len(m) != 0 {
		t.Errorf("systems of a BMC without a host: %v", m)
	}
	if got := r.do("admin", "GET", "/redfish/v1/Systems/1", "").Code; got != http.StatusNotFound {
		t.Errorf("GET of its system: %d", got)
	}
	for path, link := range map[string]string{"/redfish/v1/Managers/bmc": "ManagerForServers", "/redfish/v1/Chassis/1": "ComputerSystems"} {
		if links := r.get(t, "admin", path)["Links"].(map[string]any); links[link] != nil {
			t.Errorf("%s links to %v", path, links[link])
		}
	}
}

func TestActionsAreLogged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var lines []string
		r := newRig(t, func(c *redfishbmc.Config) {
			c.Log = func(msg string, args ...any) {
				lines = append(lines, msg+" "+args[0].(string))
			}
		})
		r.do("admin", "POST", "/redfish/v1/Managers/bmc/Actions/Manager.Reset", `{"ResetType":"ForceRestart"}`)
		r.do("admin", "POST", "/redfish/v1/Managers/bmc/LogServices/Log/Actions/LogService.ClearLog", `{}`)
		synctest.Wait()
		want := []string{`redfish: BMC restart requested (ForceRestart) by "admin" user`, `redfish: log cleared by "admin" user`}
		if strings.Join(lines, "|") != strings.Join(want, "|") {
			t.Errorf("logged %q, want %q", lines, want)
		}
	})
}

func TestNormalize(t *testing.T) {
	tests := []struct {
		name string
		edit func(*redfishbmc.Config)
		err  error
	}{
		{"defaults", func(*redfishbmc.Config) {}, nil},
		{"bad port", func(c *redfishbmc.Config) { c.HTTPSPort = 70000 }, redfishbmc.ErrBadPort},
		{"negative delay", func(c *redfishbmc.Config) { c.RestartDelay = -1 }, redfishbmc.ErrBadDelay},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := redfishbmc.DefaultConfig()
			tt.edit(&cfg)
			if err := cfg.Normalize(); !errors.Is(err, tt.err) {
				t.Errorf("Normalize = %v, want %v", err, tt.err)
			}
		})
	}
	cfg := redfishbmc.DefaultConfig()
	if cfg.HTTPSPort != 443 || cfg.RestartDelay != redfishbmc.DefaultRestartDelay {
		t.Errorf("DefaultConfig = %+v", cfg)
	}
}

func TestUUID(t *testing.T) {
	a := redfishbmc.UUID("mj11", "02:00:00:00:00:01")
	if a != redfishbmc.UUID("mj11", "02:00:00:00:00:01") {
		t.Error("UUID is not stable")
	}
	for _, other := range []string{redfishbmc.UUID("mj11", "02:00:00:00:00:02"), redfishbmc.UUID("mj1102:00:00:00:00:01"), redfishbmc.UUID("mj11", "02:00:00:00:00:01", "")} {
		if other == a {
			t.Errorf("different parts gave the same UUID %s", a)
		}
	}
	if len(a) != 36 || a[14] != '5' || strings.Count(a, "-") != 4 || !strings.ContainsRune("89ab", rune(a[19])) {
		t.Errorf("UUID %q is not in the layout of version 5", a)
	}
}

// TestUUIDFromIdentity: a target that fills in the identity after
// DefaultConfig gets a UUID of that identity.
func TestUUIDFromIdentity(t *testing.T) {
	uuid := func(serial, set string) any {
		r := newRig(t, func(c *redfishbmc.Config) {
			network, logs := c.Network, c.Logs
			*c = redfishbmc.DefaultConfig()
			c.Network, c.Logs = network, logs
			c.Identity.SerialNumber, c.Identity.UUID = serial, set
		})
		return r.get(t, "reader", "/redfish/v1/Managers/bmc")["UUID"]
	}
	if a, b := uuid("SN1", ""), uuid("SN2", ""); a == "" || a == b {
		t.Errorf("UUIDs of two serial numbers: %v, %v", a, b)
	}
	if id := redfishbmc.UUID("x"); uuid("SN1", id) != redfishbmc.UUID(id, "manager") {
		t.Error("the UUID of the target was replaced")
	}
}

// FuzzLogEntryID: whatever follows Entries/ in a request is a 200 or an error
// of the client, never a crash or a 5xx.
func FuzzLogEntryID(f *testing.F) {
	for _, s := range []string{"1", "2", "0", "-1", "x", "", "18446744073709551615", "18446744073709551616", "1/../2", "%00"} {
		f.Add(s)
	}
	r := newRig(&testing.T{}, nil)
	f.Fuzz(func(t *testing.T, id string) {
		w := r.do("reader", http.MethodGet, "/redfish/v1/Managers/bmc/LogServices/Log/Entries/"+url.PathEscape(id), "")
		if w.Code >= 500 {
			t.Fatalf("entry %q = %d: %s", id, w.Code, w.Body)
		}
	})
}
