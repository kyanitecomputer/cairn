// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package banner prints cairn's boot banner. Every line is built from data the
// image knows at run time: the board and SoC identity the target reports, the
// Go runtime, the source revisions the build recorded and the supervision
// tree. The text goes to the console writer of the central logger
// (telemetry.Logger.Console), which ends lines with CR-LF for the UART and
// keeps the banner in order with the log records.
package banner

import (
	"fmt"
	"io"
	"runtime"
	"strings"

	"src.kyanite.computer/cairn/pkg/buildinfo"
	"src.kyanite.computer/core/supervise"
)

// Title is the first banner line. The smoke test looks for it.
const Title = "Cairn Baseboard Management Controller"

// Info is what the banner reports about the image.
type Info struct {
	// Board and SoC are the identities the target reports.
	Board, SoC string
	// Runtime is the Go runtime, as GOOS/GOARCH version.
	Runtime string
	// Sources are the revisions of the components the image was built from.
	Sources []buildinfo.Component
}

// Current returns the Info of the running image for the given board and SoC.
func Current(board, soc string) Info {
	return Info{
		Board:   board,
		SoC:     soc,
		Runtime: fmt.Sprintf("%s/%s %s", runtime.GOOS, runtime.GOARCH, runtime.Version()),
		Sources: buildinfo.Components(),
	}
}

// Header writes the title, a line naming the board and runtime, and a rule.
func Header(w io.Writer, in Info) {
	sub := fmt.Sprintf("%s / TamaGo (%s)", in.Board, goarch(in.Runtime))
	rule := strings.Repeat("=", max(len(Title), len(sub)))
	fmt.Fprintf(w, "\n%s\n%s\n%s\n\n", Title, sub, rule)
}

// goarch extracts the architecture from a "GOOS/GOARCH version" string.
func goarch(rt string) string {
	rt, _, _ = strings.Cut(rt, " ")
	_, arch, _ := strings.Cut(rt, "/")
	return arch
}

// System writes the board, SoC, runtime and source revisions.
func System(w io.Writer, in Info) {
	fmt.Fprintf(w, "Board:   %s\n", in.Board)
	fmt.Fprintf(w, "SoC:     %s\n", in.SoC)
	fmt.Fprintf(w, "Runtime: %s\n", in.Runtime)
	fmt.Fprintln(w, "Sources:")
	for _, c := range in.Sources {
		fmt.Fprintf(w, "  %-12s %s\n", c.Name, c.Revision)
	}
	fmt.Fprintln(w)
}

// Services writes the supervision tree: one line per child with its restart
// policy, and its state once the supervisor runs. Child supervisors are
// listed indented below their entry.
func Services(w io.Writer, t supervise.Tree) {
	if t.Running {
		fmt.Fprintf(w, "Services (supervisor %s, %s):\n", t.Name, t.Strategy)
	} else {
		fmt.Fprintf(w, "Services (supervisor %s, %s, not running yet):\n", t.Name, t.Strategy)
	}
	writeChildren(w, t, "  ")
	fmt.Fprintln(w)
}

func writeChildren(w io.Writer, t supervise.Tree, indent string) {
	width := 0
	for _, c := range t.Children {
		width = max(width, len(c.Name))
	}
	for _, c := range t.Children {
		fmt.Fprintf(w, "%s%-*s  %s", indent, width, c.Name, c.Restart)
		if t.Running {
			fmt.Fprintf(w, "  %s", c.State)
		}
		fmt.Fprintln(w)
		if c.Sub != nil {
			writeChildren(w, *c.Sub, indent+"  ")
		}
	}
}
