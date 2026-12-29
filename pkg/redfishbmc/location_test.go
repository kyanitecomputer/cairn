// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc_test

import (
	"errors"
	"testing"
)

func TestLocationIndicator(t *testing.T) {
	const property = "LocationIndicatorActive"
	r := newRig(t, nil)
	for _, path := range []string{"/redfish/v1/Chassis/1", "/redfish/v1/Systems/1"} {
		if got, ok := r.get(t, "reader", path)[property]; ok {
			t.Errorf("%s: %v without an LED", path, got)
		}
		if w := r.do("admin", "PATCH", path, `{"LocationIndicatorActive":true}`); w.Code != 400 {
			t.Errorf("PATCH %s without an LED = %d", path, w.Code)
		}
	}
	r.board.States.AddLocation()
	for _, path := range []string{"/redfish/v1/Chassis/1", "/redfish/v1/Systems/1"} {
		for body, want := range map[string]bool{`{"LocationIndicatorActive":true}`: true, `{"LocationIndicatorActive":false}`: false} {
			if w := r.do("reader", "PATCH", path, body); w.Code != 403 {
				t.Errorf("a reader: PATCH %s = %d", path, w.Code)
			}
			if w := r.do("admin", "PATCH", path, body); w.Code != 200 {
				t.Fatalf("PATCH %s = %d: %s", path, w.Code, w.Body)
			}
			if got := r.get(t, "reader", path)[property]; got != want {
				t.Errorf("%s: %v, want %v", path, got, want)
			}
		}
		// Nothing of a PATCH that cannot be done as a whole is done.
		was := r.get(t, "reader", path)[property]
		if w := r.do("admin", "PATCH", path, `{"LocationIndicatorActive":true,"AssetTag":"x"}`); w.Code != 400 {
			t.Errorf("PATCH %s = %d", path, w.Code)
		}
		if got := r.get(t, "reader", path)[property]; got != was {
			t.Errorf("a refused PATCH changed the LED of %s", path)
		}
	}
	r.board.States.Refuse(errors.New("broken"))
	if w := r.do("admin", "PATCH", "/redfish/v1/Chassis/1", `{"LocationIndicatorActive":true}`); w.Code != 500 {
		t.Errorf("a broken LED: PATCH = %d", w.Code)
	}
}
