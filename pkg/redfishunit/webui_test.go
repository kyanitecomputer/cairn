// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishunit_test

import (
	"crypto/tls"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishunit"
)

const page = "<!doctype html><p>web UI"

// webRig is a unit with a web UI on two ports of the host. Its services run
// until the end of the test.
type webRig struct {
	unit        *redfishunit.Unit
	https, http string
	client      *http.Client
}

func newWebRig(t *testing.T, edit func(*redfishunit.Config)) *webRig {
	t.Helper()
	c := newConfig(t)
	c.Platform = platform()
	c.Certs = &memCerts{}
	c.WebUI = fstest.MapFS{"index.html": {Data: []byte(page)}}
	r := &webRig{https: freeAddr(t), http: freeAddr(t)}
	c.Listen = func(int) (net.Listener, error) { return net.Listen("tcp", r.https) }
	c.ListenHTTP = func(int) (net.Listener, error) { return net.Listen("tcp", r.http) }
	if edit != nil {
		edit(&c)
	}
	var err error
	if r.unit, err = redfishunit.New(c); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*redfishbmc.Service{r.unit.Service, r.unit.Redirect} {
		if s == nil {
			continue
		}
		done := make(chan struct{})
		go func() {
			_ = s.Run(t.Context())
			close(done)
		}()
		t.Cleanup(func() { <-done })
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	t.Cleanup(tr.CloseIdleConnections)
	r.client = &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return r
}

// freeAddr returns an address of the host that nobody listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// get returns the status and body of a page, 0 if the port is closed.
func (r *webRig) get(url string) (int, string, http.Header) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		panic(err)
	}
	req.Header.Set("Accept", "text/html")
	resp, err := r.client.Do(req)
	if err != nil {
		return 0, "", nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header
}

// want is what the ports answer in one state of the BMC: 0 is a closed port.
type want struct{ root, redfish, api, redirect int }

func (r *webRig) state() want {
	var w want
	w.root, _, _ = r.get("https://" + r.https + "/")
	w.redfish, _, _ = r.get("https://" + r.https + "/redfish/v1/")
	w.api, _, _ = r.get("https://" + r.https + "/api/connect/x")
	w.redirect, _, _ = r.get("http://" + r.http + "/")
	return w
}

func (r *webRig) expect(t *testing.T, name string, w want) {
	t.Helper()
	var got want
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if got = r.state(); got == w {
			return
		}
	}
	t.Fatalf("%s: got %+v, want %+v", name, got, w)
}

// TestWebUIStates goes through what the BMC offers in each state.
func TestWebUIStates(t *testing.T) {
	r := newWebRig(t, nil)
	run(t, r.unit.WebUI.Run, "on")
	r.expect(t, "no administrator", want{})
	createAdmin(t, r.unit)
	r.expect(t, "both on", want{200, 200, 404, 307})
	if _, body, _ := r.get("https://" + r.https + "/nodes/a"); body != page {
		t.Errorf("a page of the web UI: %q", body)
	}
	if _, body, _ := r.get("https://" + r.https + "/redfishy"); body != page {
		t.Errorf("a path that only begins like Redfish: %q", body)
	}
	run(t, r.unit.Toggle.Run, "off")
	r.expect(t, "Redfish off", want{200, 404, 404, 307})
	run(t, r.unit.WebUI.Run, "off")
	r.expect(t, "both off", want{})
	run(t, r.unit.Toggle.Run, "on")
	r.expect(t, "web UI off", want{401, 200, 401, 0})
	run(t, r.unit.WebUI.Run, "on")
	r.expect(t, "both on again", want{200, 200, 404, 307})
}

// TestTurnedOffEndsRequests: a connection that is open when the web UI or
// Redfish is turned off is closed, also if the port stays open for the other.
func TestTurnedOffEndsRequests(t *testing.T) {
	for _, name := range []string{"webui", "redfish"} {
		t.Run(name, func(t *testing.T) {
			r := newWebRig(t, nil)
			run(t, r.unit.WebUI.Run, "on")
			createAdmin(t, r.unit)
			r.expect(t, "both on", want{200, 200, 404, 307})
			conn, err := tls.Dial("tcp", r.https, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if name == "webui" {
				run(t, r.unit.WebUI.Run, "off")
			} else {
				run(t, r.unit.Toggle.Run, "off")
			}
			if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			_, err = conn.Read(make([]byte, 1))
			if err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("the connection was kept: %v", err)
			}
		})
	}
}

// TestRedfishIsTheSame: neither the web UI in the image nor turning it on
// changes an answer of Redfish.
func TestRedfishIsTheSame(t *testing.T) {
	answers := func(r *webRig) map[string]string {
		m := make(map[string]string)
		for _, path := range []string{"/redfish", "/redfish/", "/redfish/v1", "/redfish/v1/", "/redfish/v1/$metadata", "/redfish/v1/Managers", "/redfish/v1/gone"} {
			status, body, header := r.get("https://" + r.https + path)
			header = maps.Clone(header)
			header.Del("Date")
			var b strings.Builder
			_ = header.Write(&b) // sorted
			m[path] = http.StatusText(status) + "\n" + b.String() + body
		}
		return m
	}
	plain := newWebRig(t, func(c *redfishunit.Config) { c.WebUI = nil })
	if plain.unit.Redirect != nil || len(plain.unit.Commands()) != 2 {
		t.Error("an image without a web UI has its service or command")
	}
	createAdmin(t, plain.unit)
	plain.expect(t, "without a web UI", want{401, 200, 401, 0})
	before := answers(plain)

	r := newWebRig(t, nil)
	createAdmin(t, r.unit)
	r.expect(t, "off", want{401, 200, 401, 0})
	off := answers(r)
	run(t, r.unit.WebUI.Run, "on")
	r.expect(t, "on", want{200, 200, 404, 307})
	on := answers(r)
	for path, want := range before {
		if off[path] != want {
			t.Errorf("%s with the web UI off:\n%s\nwithout one:\n%s", path, off[path], want)
		}
		if on[path] != want {
			t.Errorf("%s with the web UI on:\n%s\nwithout one:\n%s", path, on[path], want)
		}
	}
}

func TestWebUICommand(t *testing.T) {
	r := newWebRig(t, nil)
	if out := run(t, r.unit.WebUI.Run); !strings.Contains(out, "Web UI: off\nNetwork management: ") {
		t.Errorf("webui = %q", out)
	}
	if out := run(t, r.unit.WebUI.Run, "maybe"); out != "usage: webui [on|off]" {
		t.Errorf("webui maybe = %q", out)
	}
	if out := run(t, r.unit.WebUI.Run, "on"); !strings.Contains(out, "Web UI is off again after a restart") {
		t.Errorf("webui on, with a store in RAM = %q", out)
	}
	createAdmin(t, r.unit)
	r.expect(t, "both on", want{200, 200, 404, 307})
	if out := run(t, r.unit.Toggle.Run); !strings.Contains(out, "listening (Redfish, web UI)") {
		t.Errorf("redfish = %q", out)
	}
	run(t, r.unit.Toggle.Run, "off")
	r.expect(t, "Redfish off", want{200, 404, 404, 307})
	if out := run(t, r.unit.WebUI.Run); !strings.Contains(out, "listening (web UI)") {
		t.Errorf("webui without Redfish = %q", out)
	}
}

func TestNoRedirect(t *testing.T) {
	r := newWebRig(t, func(c *redfishunit.Config) { c.NoRedirect = true })
	if r.unit.Redirect != nil {
		t.Error("there is a service for port 80")
	}
}
