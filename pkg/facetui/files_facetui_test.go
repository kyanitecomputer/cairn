// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build facetui

package facetui

import (
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"strconv"
	"strings"
	"testing"

	"src.kyanite.computer/core/webui/static"
)

// maxSize is what the files may take of the 16 MiB that fstart loads. They have
// 0.55 MB; more than this is worth a look.
const maxSize = 700_000

func TestFiles(t *testing.T) {
	files := Files()
	var size int64
	scripts := 0
	err := fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		size += info.Size()
		switch path.Ext(strings.TrimSuffix(p, ".gz")) {
		case ".js", ".css", ".html", ".json", ".txt":
			if !strings.HasSuffix(p, ".gz") {
				t.Errorf("%s is not compressed", p)
			}
		case ".br":
			t.Errorf("%s is a second copy", p)
		}
		if strings.HasPrefix(p, "_app/") && strings.HasSuffix(p, ".js.gz") {
			scripts++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d bytes", size)
	if size > maxSize {
		t.Errorf("the web UI has %d bytes, more than %d", size, maxSize)
	}
	if scripts != 1 {
		t.Errorf("%d scripts, want 1: a browser opens a TLS connection for each", scripts)
	}
}

func TestLicensesAreIn(t *testing.T) {
	f, err := Files().Open("licenses.txt.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(text), "Mozilla Public License") {
		t.Error("licenses.txt lacks the license of noVNC")
	}
}

// TestServed serves the files like the BMC does.
func TestServed(t *testing.T) {
	h, err := static.New(Files())
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	page := get("/")
	csp := page.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self' 'sha256-", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("policy %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-inline") {
		t.Errorf("policy %q allows inline code", csp)
	}

	// What the server says of the size without unpacking has to be right.
	err = fs.WalkDir(Files(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		w := get("/" + strings.TrimSuffix(p, ".gz"))
		if got := w.Header().Get("Content-Length"); w.Code != http.StatusOK || got != strconv.Itoa(w.Body.Len()) {
			t.Errorf("%s: status %d, Content-Length %s of %d bytes", p, w.Code, got, w.Body.Len())
		}
		if got := w.Header().Get("Content-Type"); got == "application/octet-stream" {
			t.Errorf("%s has no content type", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
