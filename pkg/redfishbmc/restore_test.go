// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
)

// restore is a setting that takes up to 600 s.
type restore struct {
	policy string
	delay  time.Duration
	full   error
}

func (r *restore) PowerRestore() string        { return r.policy }
func (r *restore) PowerOnDelay() time.Duration { return r.delay }

func (r *restore) SetRestore(policy string, delay time.Duration) error {
	if delay < 0 || delay > 600*time.Second || policy != config.RestoreOff && policy != config.RestoreOn && policy != config.RestoreLast {
		return config.ErrInvalidValue
	}
	if r.full == nil {
		r.policy, r.delay = policy, delay
	}
	return r.full
}

func TestPowerRestorePolicy(t *testing.T) {
	const system = "/redfish/v1/Systems/1"
	set := &restore{policy: config.RestoreOff}
	r := newRig(t, func(c *redfishbmc.Config) { c.Restore = set })
	r.board.States.AddLocation()
	expect := func(policy string, delay float64) {
		t.Helper()
		s := r.get(t, "reader", system)
		if s["PowerRestorePolicy"] != policy || s["PowerOnDelaySeconds"] != delay {
			t.Errorf("%v after %v s, want %s after %v s", s["PowerRestorePolicy"], s["PowerOnDelaySeconds"], policy, delay)
		}
	}
	expect("AlwaysOff", 0)
	for _, tt := range []struct {
		body   string
		code   int
		policy string
		delay  float64
	}{
		{`{"PowerRestorePolicy":"AlwaysOn"}`, 200, "AlwaysOn", 0},
		{`{"PowerOnDelaySeconds":30}`, 200, "AlwaysOn", 30},
		{`{"PowerRestorePolicy":"LastState","PowerOnDelaySeconds":5,"LocationIndicatorActive":true}`, 200, "LastState", 5},
		{`{"PowerRestorePolicy":"Sometimes"}`, 400, "LastState", 5},
		{`{"PowerOnDelaySeconds":1.5}`, 400, "LastState", 5},
		{`{"PowerOnDelaySeconds":1e300}`, 400, "LastState", 5},
		{`{"PowerOnDelaySeconds":601}`, 400, "LastState", 5},
		{`{"PowerRestorePolicy":"AlwaysOn","AssetTag":"x"}`, 400, "LastState", 5},
	} {
		if w := r.do("admin", http.MethodPatch, system, tt.body); w.Code != tt.code {
			t.Errorf("PATCH %s = %d, want %d: %s", tt.body, w.Code, tt.code, w.Body)
		}
		expect(tt.policy, tt.delay)
	}
	if got := r.get(t, "reader", system)["LocationIndicatorActive"]; got != true {
		t.Errorf("the LED of the same PATCH is %v", got)
	}
	set.full = errors.New("full")
	if w := r.do("admin", http.MethodPatch, system, `{"PowerOnDelaySeconds":1}`); w.Code != http.StatusInternalServerError {
		t.Errorf("a full store: %d", w.Code)
	}
}

func TestHostSerialConsole(t *testing.T) {
	const system = "/redfish/v1/Systems/1"
	r := newRig(t, func(c *redfishbmc.Config) { c.HostSSHPort = 2200 })
	console, _ := r.get(t, "reader", system)["SerialConsole"].(map[string]any)
	if ssh, _ := console["SSH"].(map[string]any); ssh["Port"] != 2200.0 || ssh["ServiceEnabled"] != true {
		t.Errorf("SerialConsole = %v", console)
	}
	if got, ok := newRig(t, nil).get(t, "reader", system)["SerialConsole"]; ok {
		t.Errorf("a host without a console has SerialConsole %v", got)
	}
}

func TestNoRestorePolicy(t *testing.T) {
	r := newRig(t, nil)
	if got, ok := r.get(t, "reader", "/redfish/v1/Systems/1")["PowerRestorePolicy"]; ok {
		t.Errorf("a BMC that cannot switch its host has the policy %v", got)
	}
	if w := r.do("admin", http.MethodPatch, "/redfish/v1/Systems/1", `{"PowerRestorePolicy":"AlwaysOn"}`); w.Code != http.StatusBadRequest {
		t.Errorf("PATCH = %d", w.Code)
	}
}
