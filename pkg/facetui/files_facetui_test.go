// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build facetui

package facetui

import (
	"compress/gzip"
	"io"
	"io/fs"
	"path"
	"strings"
	"testing"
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
