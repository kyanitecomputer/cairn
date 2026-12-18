// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package pwprompt reads a secret from a terminal line without echoing it, so
// that a password typed on the serial console shows up neither on the screen
// nor in the history of the shell, and cannot be read over a shoulder or
// from a terminal log.
package pwprompt

import (
	"errors"
	"io"
	"unicode/utf8"
)

// MaxLen bounds what is read: longer input is refused, not cut, as a
// password that is silently shortened is one nobody knows.
const MaxLen = 1024

// Errors returned by [Read].
var (
	// ErrCanceled reports that the user gave up with Ctrl-C, or with Ctrl-D
	// on an empty line.
	ErrCanceled = errors.New("pwprompt: canceled")
	// ErrTooLong reports input longer than [MaxLen].
	ErrTooLong = errors.New("pwprompt: input too long")
)

const (
	ctrlC  = 0x03
	ctrlD  = 0x04
	bs     = 0x08
	ctrlU  = 0x15
	escape = 0x1b
	del    = 0x7f
)

// Read writes prompt to rw, reads a line from it byte by byte and returns it
// without the line end. Nothing is echoed but the line end. Backspace and
// Delete remove the last character, Ctrl-U the whole line, and the escape
// sequences of cursor keys are ignored. Reading r must block until a byte is
// there.
//
// A line ends at CR or LF. An LF on an empty line is ignored: it is the rest of
// the CR LF that ended the line before, of the command or of another prompt.
func Read(r io.Reader, w io.Writer, prompt string) (string, error) {
	if _, err := io.WriteString(w, prompt); err != nil {
		return "", err
	}
	// Whatever way out, the cursor is on a new line for what follows.
	defer func() { _, _ = io.WriteString(w, "\r\n") }()

	var line []byte
	var b [1]byte
	for {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", err
		}
		switch c := b[0]; c {
		case '\r':
			return string(line), nil
		case '\n':
			if len(line) > 0 {
				return string(line), nil
			}
		case ctrlC:
			return "", ErrCanceled
		case ctrlD:
			if len(line) == 0 {
				return "", ErrCanceled
			}
		case bs, del:
			if len(line) > 0 {
				_, n := utf8.DecodeLastRune(line)
				line = line[:len(line)-n]
			}
		case ctrlU:
			line = line[:0]
		case escape:
			if err := skipEscape(r); err != nil {
				return "", err
			}
		default:
			if c < ' ' {
				continue
			}
			if len(line) == MaxLen {
				return "", ErrTooLong
			}
			line = append(line, c)
		}
	}
}

// skipEscape reads what follows an ESC: a CSI sequence up to its final byte,
// or one more character.
func skipEscape(r io.Reader) error {
	var b [1]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return err
	}
	if b[0] != '[' && b[0] != 'O' {
		return nil
	}
	// A parameter and intermediate bytes are 0x20-0x3f; the final one 0x40-0x7e.
	// A bound keeps a stream of junk from holding the prompt for ever.
	for range 16 {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return err
		}
		if b[0] >= 0x40 {
			return nil
		}
	}
	return nil
}
