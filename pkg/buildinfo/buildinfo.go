// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package buildinfo reports the source revisions a cairn image was built from.
//
// The build sets them with the linker, for example
//
//	-X src.kyanite.computer/cairn/pkg/buildinfo.cairnRev=<commit>
//
// An unset cairn revision falls back to the VCS stamp the Go toolchain
// records for the main module; anything else unset reads "unknown".
package buildinfo

import (
	"runtime/debug"
	"strings"
)

// Set by the linker (-X).
var (
	cairnRev      string
	coreRev       string
	tamagoRev     string
	aspeedGoRev   string
	lnetoRev      string
	screeRev      string
	schemaRev     string
	dmtfRev       string
	natsServerRev string
	redfishRev    string
	facetRev      string
)

// Unknown is the revision of a component the build did not record.
const Unknown = "unknown"

// Component is one source tree that went into the image.
type Component struct {
	Name     string
	Revision string
}

// Components returns the revision of every component, cairn first. The web UI,
// facet, is one only in a build that has it.
func Components() []Component {
	cs := []Component{
		{"cairn", cairnRev},
		{"core", coreRev},
		{"tamago", tamagoRev},
		{"aspeed-go", aspeedGoRev},
		{"lneto", lnetoRev},
		{"scree", screeRev},
		{"schema", schemaRev},
		{"dmtf", dmtfRev},
		{"nats-server", natsServerRev},
		{"redfish", redfishRev},
	}
	if facetRev != "" {
		cs = append(cs, Component{"facet", facetRev})
	}
	return resolve(cs, vcsRevision(), variant)
}

// resolve fills in missing revisions: cairn's from vcs, the rest as Unknown.
func resolve(cs []Component, vcs, variant string) []Component {
	for i := range cs {
		rev := &cs[i].Revision
		if *rev == "" && cs[i].Name == "cairn" {
			*rev = vcs
		}
		if *rev == "" {
			*rev = Unknown
		}
		if cs[i].Name == "cairn" {
			*rev += variant
		}
	}
	return cs
}

// Version returns the revision of cairn in its short form.
func Version() string {
	for _, c := range Components() {
		if c.Name == "cairn" {
			return Short(c.Revision)
		}
	}
	return Unknown
}

// Short cuts the commit of a revision to 12 digits and keeps what marks a
// special build.
func Short(rev string) string {
	const digits = 12
	commit, mark, marked := strings.Cut(rev, "+")
	if len(commit) > digits {
		commit = commit[:digits]
	}
	if marked {
		return commit + "+" + mark
	}
	return commit
}

// vcsRevision returns the main module's VCS revision, suffixed with -dirty
// when the tree had local changes, or "" when none was recorded.
func vcsRevision() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return revisionFromSettings(bi.Settings)
}

func revisionFromSettings(settings []debug.BuildSetting) string {
	var rev string
	var dirty bool
	for _, s := range settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev != "" && dirty {
		rev += "-dirty"
	}
	return rev
}
