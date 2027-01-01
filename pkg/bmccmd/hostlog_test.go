// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package bmccmd_test

import (
	"errors"
	"strings"
	"testing"

	"src.kyanite.computer/cairn/pkg/bmccmd"
	"src.kyanite.computer/cairn/pkg/consolebus"
)

func TestHostLog(t *testing.T) {
	var c consolebus.Chunk
	var err error
	s := bmccmd.HostLog(func() (consolebus.Chunk, error) { return c, err })
	if out := s.Text(); out != "the host printed nothing since the BMC started" {
		t.Errorf("nothing printed: %q", out)
	}
	c.Data = []byte("login: \r\n")
	if out := s.Text(); out != "login: \n" {
		t.Errorf("hostlog = %q", out)
	}
	err = errors.New("no answer")
	if out := s.Text(); !strings.Contains(out, "no answer") {
		t.Errorf("an error: %q", out)
	}
}

func TestPlainText(t *testing.T) {
	for in, want := range map[string]string{
		"a\tb\r\nc":                          "a\tb\nc",
		"\x1b[1;31mred\x1b[0m \x1b[2J\x1b[H": "red ",
		"\x1b]0;title\x07x\x1b]52;c;eA==\x1b\\y\x1b(B\x1bcz": "xyz",
		"grüß\x00\x07\x7f\xff":                               "grüß?",
		"\u009b31mx\x1b":                                     "31mx",
		"cut \x1b[3":                                         "cut 3",
		"\x1bP1;2|secret\x1b\\done":                          "done",
	} {
		if got := bmccmd.PlainText([]byte(in)); got != want {
			t.Errorf("PlainText(%q) = %q, want %q", in, got, want)
		}
	}
}
