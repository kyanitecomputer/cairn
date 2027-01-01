// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package bmccmd

import (
	"regexp"
	"strings"
	"unicode"

	"src.kyanite.computer/cairn/pkg/consolebus"
)

// HostLog returns the section that shows what the host printed on its serial
// console.
func HostLog(last func() (consolebus.Chunk, error)) Section {
	return Section{
		Name: "hostlog",
		Help: "last output of the host",
		Text: func() string {
			c, err := last()
			switch {
			case err != nil:
				return "the console of the host does not answer: " + err.Error()
			case len(c.Data) == 0:
				return "the host printed nothing since the BMC started"
			}
			return PlainText(c.Data)
		},
	}
}

// control matches the control sequences of a terminal: those with parameters,
// those with a text, and the short ones.
var control = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|[\]PX^_][^\x07\x1b]*(?:\x07|\x1b\\)?|[ -/]*[0-~])`)

// PlainText returns the text in the output of a terminal, without what moves the
// cursor, changes the colours or talks to the terminal. The host is not to be
// trusted with that.
func PlainText(b []byte) string {
	s := control.ReplaceAllString(strings.ToValidUTF8(string(b), "?"), "")
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}
