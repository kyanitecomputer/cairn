// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestClientsUseTheBus: whoever shows a state or asks for an action does it over
// the internal bus, as somebody in another BMC would, and not by calling the
// service that owns it.
func TestClientsUseTheBus(t *testing.T) {
	const pkg = "src.kyanite.computer/cairn/pkg/"
	clients := []string{"bmccmd", "configcmd", "hostssh", "panel", "redfishbmc", "redfishunit", "restore", "usercmd"}
	owners := []string{pkg + "bmcstate", pkg + "control", pkg + "hostconsole", pkg + "hostpower", pkg + "indicator", pkg + "sensor"}
	for _, client := range clients {
		files, err := filepath.Glob(filepath.Join("pkg", client, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no files of %s: %v", client, err)
		}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, i := range f.Imports {
				if path, _ := strconv.Unquote(i.Path.Value); slices.Contains(owners, path) {
					t.Errorf("%s imports %s, use the bus", name, path)
				}
			}
		}
	}
}
