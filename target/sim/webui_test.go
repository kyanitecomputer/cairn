// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build linux && facetui

package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestWebUI: the simulator offers the page beside Redfish, and the console says
// so.
func TestWebUI(t *testing.T) {
	r := start(t, t.TempDir(), admin)
	r.ready(t)
	if status, _ := r.get(t, "/", "", ""); status != http.StatusOK {
		t.Errorf("GET / = %d", status)
	}
	if status, _ := r.get(t, "/redfish/v1/", "", ""); status != http.StatusOK {
		t.Errorf("GET /redfish/v1/ = %d", status)
	}
	r.keyboard("webui\r")
	const want = "Web UI: on\r\nNetwork management: listening (Redfish, web UI)"
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(r.out.String(), want); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("webui does not show what is offered:\n%s", r.out)
		}
	}
}
