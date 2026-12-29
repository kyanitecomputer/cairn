// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testAdmin    = "admin"
	testPassword = "correct horse battery"
)

// lockedBuffer is the console output of a test: the log and the shell write
// to it from different goroutines.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// rig is a running simulator and the keyboard of its console.
type rig struct {
	sim  *Sim
	out  *lockedBuffer
	keys *io.PipeWriter
	done chan error
	stop context.CancelFunc
	dir  string
}

// start builds and runs a simulator on a port of the host that the system
// picks, with the certificates in dir.
func start(t *testing.T, dir string, edit func(*Config)) *rig {
	t.Helper()
	r := &rig{out: &lockedBuffer{}, done: make(chan error, 1), dir: dir}
	in, keys := io.Pipe()
	r.keys = keys
	cfg := DefaultConfig()
	cfg.Listen = "127.0.0.1:0"
	cfg.CacheDir = dir
	cfg.In, cfg.Out = in, r.out
	if edit != nil {
		edit(&cfg)
	}
	var err error
	if r.sim, err = New(cfg); err != nil {
		t.Fatalf("New: %v\n%s", err, r.out)
	}
	ctx, stop := context.WithCancel(t.Context())
	r.stop = stop
	go func() { r.done <- r.sim.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		<-r.done
		keys.Close()
	})
	return r
}

// admin is the edit of a configuration that seeds the administrator.
func admin(c *Config) {
	c.Admin = testAdmin
	c.Password = func() (string, error) { return testPassword, nil }
}

// keyboard types text on the console. It does not wait for the console to read
// it, as a command may ask for more.
func (r *rig) keyboard(text string) {
	go func() { _, _ = io.WriteString(r.keys, text) }()
}

// ready waits for the listener.
func (r *rig) ready(t *testing.T) {
	t.Helper()
	select {
	case <-r.sim.Ready():
	case err := <-r.done:
		t.Fatalf("the simulator ended before it listened: %v\n%s", err, r.out)
	case <-t.Context().Done():
		t.Fatalf("not listening\n%s", r.out)
	}
}

// stopped stops the simulator and waits for it.
func (r *rig) stopped(t *testing.T) {
	t.Helper()
	r.stop()
	if err := <-r.done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	r.done <- nil
}

// certificates reads the certificates of the cache directory.
func certificates(t *testing.T, dir string) []*x509.Certificate {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*"+certSuffix))
	if err != nil || len(files) == 0 {
		t.Fatalf("no certificates in %s: %v", dir, err)
	}
	var certs []*x509.Certificate
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for b, rest := pem.Decode(data); b != nil; b, rest = pem.Decode(rest) {
			if b.Type != "CERTIFICATE" {
				continue
			}
			// Go cannot parse the ML-DSA certificate, and needs not: it
			// verifies with the other one.
			if c, err := x509.ParseCertificate(b.Bytes); err == nil {
				certs = append(certs, c)
			}
		}
	}
	return certs
}

// client returns a client that trusts the cached certificates.
func (r *rig) client(t *testing.T) *http.Client {
	t.Helper()
	pool := x509.NewCertPool()
	for _, c := range certificates(t, r.dir) {
		pool.AddCert(c)
	}
	return &http.Client{Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: pool},
		ForceAttemptHTTP2: true,
	}}
}

func (r *rig) url(path string) string { return "https://" + r.sim.Addr().String() + path }

// get fetches path with the credentials and returns the status and the
// protocol.
func (r *rig) get(t *testing.T, path, user, password string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, r.url(path), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(user, password)
	c := r.client(t)
	defer c.CloseIdleConnections()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v\n%s", path, err, r.out)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, resp.Proto
}

// do sends a request with the credentials and returns the status and the
// body.
func (r *rig) do(t *testing.T, method, path, user, password, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, r.url(path), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(user, password)
	req.Header.Set("Content-Type", "application/json")
	c := r.client(t)
	defer c.CloseIdleConnections()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", method, path, err, r.out)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestPasswordMustChange follows an account that an administrator makes over
// Redfish: it may do nothing but change its password, until it has.
func TestPasswordMustChange(t *testing.T) {
	r := start(t, t.TempDir(), admin)
	r.ready(t)
	const (
		accounts = "/redfish/v1/AccountService/Accounts"
		given    = "given by the administrator"
		chosen   = "chosen by the operator"
	)
	if got, _ := r.get(t, "/redfish/v1/Managers", testAdmin, testPassword); got != http.StatusOK {
		t.Fatalf("the administrator seeded by -admin does not log in: %d", got)
	}
	body := `{"UserName":"op","Password":"` + given + `","RoleId":"Operator"}`
	if got, resp := r.do(t, http.MethodPost, accounts, testAdmin, testPassword, body); got != http.StatusCreated || !strings.Contains(resp, `"PasswordChangeRequired":true`) {
		t.Fatalf("create: %d %s", got, resp)
	}
	if got, resp := r.do(t, http.MethodGet, "/redfish/v1/Managers", "op", given, ""); got != http.StatusForbidden || !strings.Contains(resp, "PasswordChangeRequired") {
		t.Errorf("an account that must change its password reads the managers: %d %s", got, resp)
	}
	if got, _ := r.do(t, http.MethodGet, accounts+"/op", "op", given, ""); got != http.StatusOK {
		t.Errorf("it cannot read its own account: %d", got)
	}
	if got, resp := r.do(t, http.MethodPatch, accounts+"/op", "op", given, `{"Password":"`+chosen+`"}`); got != http.StatusOK {
		t.Fatalf("change of its own password: %d %s", got, resp)
	}
	if got, _ := r.get(t, "/redfish/v1/Managers", "op", chosen); got != http.StatusOK {
		t.Errorf("after the change: %d, want 200", got)
	}
	if got, _ := r.get(t, "/redfish/v1/Managers", "op", given); got != http.StatusUnauthorized {
		t.Errorf("the old password: %d, want 401", got)
	}
	if acc, ok := r.sim.bmc.Accounts().Get("op"); !ok || acc.PasswordChangeRequired {
		t.Errorf("the console's view of the account: %+v, %t", acc, ok)
	}
}

// TestBasicIsRemembered checks that the requests of a client with Basic
// authentication share a password check, which the log has a line for each of,
// and that a session login has its own.
func TestBasicIsRemembered(t *testing.T) {
	r := start(t, t.TempDir(), admin)
	r.ready(t)
	logins := func() int { return strings.Count(r.out.String(), "event=login ") }
	for range 3 {
		if got, _ := r.get(t, "/redfish/v1/Managers", testAdmin, testPassword); got != http.StatusOK {
			t.Fatalf("status %d", got)
		}
	}
	if n := logins(); n != 1 {
		t.Errorf("%d password checks for 3 requests, want 1\n%s", n, r.out)
	}
	body := `{"UserName":"` + testAdmin + `","Password":"` + testPassword + `"}`
	if got, resp := r.do(t, http.MethodPost, "/redfish/v1/SessionService/Sessions", testAdmin, testPassword, body); got != http.StatusCreated {
		t.Fatalf("session login: %d %s", got, resp)
	}
	if n := logins(); n != 2 {
		t.Errorf("%d password checks after the session login, want 2", n)
	}
}

func TestRedfishRoot(t *testing.T) {
	r := start(t, t.TempDir(), admin)
	r.ready(t)
	for _, tc := range []struct {
		name           string
		path           string
		user, password string
		want           int
	}{
		{"service root", "/redfish/v1/", testAdmin, testPassword, http.StatusOK},
		{"managers", "/redfish/v1/Managers", testAdmin, testPassword, http.StatusOK},
		{"wrong password", "/redfish/v1/Managers", testAdmin, "wrong", http.StatusUnauthorized},
		{"unknown user", "/redfish/v1/Managers", "nobody", testPassword, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, proto := r.get(t, tc.path, tc.user, tc.password)
			if got != tc.want {
				t.Errorf("status %d, want %d", got, tc.want)
			}
			if !http2Offered && proto != "HTTP/1.1" {
				t.Errorf("protocol %s, want HTTP/1.1 from a build without HTTP/2", proto)
			}
		})
	}
}

// TestSensors reads a value that goes from its driver over the bus to Redfish.
func TestSensors(t *testing.T) {
	r := start(t, t.TempDir(), admin)
	r.ready(t)
	var code int
	var body string
	for range 50 {
		code, body = r.do(t, http.MethodGet, "/redfish/v1/Chassis/1/Sensors/CPU_TEMP", testAdmin, testPassword, "")
		if strings.Contains(body, `"Reading":48.5`) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if code != http.StatusOK || !strings.Contains(body, `"Reading":48.5`) || !strings.Contains(body, `"Health":"OK"`) {
		t.Errorf("CPU_TEMP = %d %s", code, body)
	}
	if _, body := r.do(t, http.MethodGet, "/redfish/v1/Chassis/1", testAdmin, testPassword, ""); !strings.Contains(body, `"Health":"Warning"`) {
		t.Errorf("a chassis with a sensor that cannot be read: %s", body)
	}
}

// TestALPN checks what the listener offers a client that prefers HTTP/2, as
// curl does: a build without HTTP/2 must not accept it, or such a client
// hangs (golang/go#84268).
func TestALPN(t *testing.T) {
	r := start(t, t.TempDir(), admin)
	r.ready(t)
	conn, err := tls.Dial("tcp", r.sim.Addr().String(), &tls.Config{
		InsecureSkipVerify: true,
		NextProtos:         []string{"h2", "http/1.1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	got := conn.ConnectionState().NegotiatedProtocol
	if !http2Offered && got != "http/1.1" || got != "http/1.1" && got != "h2" {
		t.Errorf("negotiated %q", got)
	}
}

func TestCurl(t *testing.T) {
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("no curl")
	}
	r := start(t, t.TempDir(), admin)
	r.ready(t)
	bundle := filepath.Join(t.TempDir(), "ca.pem")
	if err := writeCA(r.dir, bundle); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), curl, "-sS", "--max-time", "60", "--cacert", bundle,
		"-u", testAdmin+":"+testPassword, "-o", "/dev/null", "-w", "%{http_code} HTTP/%{http_version}",
		r.url("/redfish/v1/")).CombinedOutput()
	if err != nil {
		t.Fatalf("curl: %v: %s", err, out)
	}
	got := string(out)
	if !http2Offered && got != "200 HTTP/1.1" || !strings.HasPrefix(got, "200 HTTP/") {
		t.Errorf("curl got %q", got)
	}
}

// TestCertCache checks that a second start serves the certificates of the
// first, which is what keeps a browser exception valid.
func TestCertCache(t *testing.T) {
	dir := t.TempDir()
	served := func() ([]byte, string) {
		r := start(t, dir, admin)
		r.ready(t)
		conn, err := tls.Dial("tcp", r.sim.Addr().String(), &tls.Config{InsecureSkipVerify: true})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		raw := conn.ConnectionState().PeerCertificates[0].Raw
		r.stopped(t)
		return raw, r.out.String()
	}
	first, firstLog := served()
	files, _ := filepath.Glob(filepath.Join(dir, "*"+certSuffix))
	if len(files) != 2 {
		t.Fatalf("cache has %v, want two certificates", files)
	}
	for _, name := range files {
		if st, err := os.Stat(name); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v, want mode 0600", name, st, err)
		}
	}
	second, secondLog := served()
	if !bytes.Equal(first, second) {
		t.Error("the second start served another certificate")
	}
	for _, tc := range []struct{ name, log, want string }{
		{"first", firstLog, "TLS certificates generated and stored"},
		{"second", secondLog, "TLS certificates loaded from the store"},
	} {
		if !strings.Contains(tc.log, tc.want) {
			t.Errorf("%s start: log lacks %q:\n%s", tc.name, tc.want, tc.log)
		}
	}
}

// TestConsoleAdmin follows the board: nothing listens until an administrator
// is made on the console, and reboot ends the simulator.
func TestConsoleAdmin(t *testing.T) {
	r := start(t, t.TempDir(), nil)
	r.keyboard("user add " + testAdmin + " Administrator\r" + twice(testPassword))
	r.ready(t)
	if got, _ := r.get(t, "/redfish/v1/", testAdmin, testPassword); got != http.StatusOK {
		t.Errorf("status %d, want 200", got)
	}
	if strings.Contains(r.out.String(), testPassword) {
		t.Error("the password is on the console")
	}
	r.keyboard("reboot\r")
	if err := <-r.done; err != nil {
		t.Errorf("Run after reboot: %v", err)
	}
	r.done <- nil
}

func TestNoAdminNoListener(t *testing.T) {
	r := start(t, t.TempDir(), nil)
	select {
	case <-r.sim.Ready():
		t.Fatal("listening without an administrator")
	default:
	}
	r.stopped(t)
	select {
	case <-r.sim.Ready():
		t.Fatal("listened while stopping")
	default:
	}
}

func TestNew(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Config)
		want error
		msg  string
	}{
		{"defaults", func(*Config) {}, nil, ""},
		{"bad listen address", func(c *Config) { c.Listen = "8443" }, ErrBadListen, ""},
		{"bad port", func(c *Config) { c.Listen = "127.0.0.1:http" }, ErrBadListen, ""},
		{"port out of range", func(c *Config) { c.Listen = "127.0.0.1:70000" }, ErrBadListen, ""},
		{"admin without password", func(c *Config) { c.Admin = "root" }, ErrNoPassword, ""},
		{"password fails", func(c *Config) {
			c.Admin = "root"
			c.Password = func() (string, error) { return "", errors.New("no terminal") }
		}, nil, "no terminal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Listen = "127.0.0.1:0"
			cfg.CacheDir = t.TempDir()
			cfg.In, cfg.Out = strings.NewReader(""), &lockedBuffer{}
			tc.edit(&cfg)
			_, err := New(cfg)
			switch {
			case tc.want != nil && !errors.Is(err, tc.want):
				t.Fatalf("New = %v, want %v", err, tc.want)
			case tc.msg != "" && (err == nil || !strings.Contains(err.Error(), tc.msg)):
				t.Fatalf("New = %v, want %q", err, tc.msg)
			case tc.want == nil && tc.msg == "" && err != nil:
				t.Fatal(err)
			}
		})
	}
}

func TestDefaultConfig(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", "/xdg")
	c := DefaultConfig()
	if c.Listen != "127.0.0.1:8443" {
		t.Errorf("Listen = %q", c.Listen)
	}
	if c.CacheDir != "/xdg/cairn-sim" {
		t.Errorf("CacheDir = %q", c.CacheDir)
	}
	if c.In != os.Stdin || c.Out != os.Stdout {
		t.Error("the console is not on the standard streams")
	}
}
