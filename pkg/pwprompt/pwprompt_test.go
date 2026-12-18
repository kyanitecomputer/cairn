// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package pwprompt

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestRead(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
		err   error
	}{
		{"plain", "secret\r", "secret", nil},
		{"line feed ends it too", "secret\n", "secret", nil},
		{"empty", "\r", "", nil},
		{"backspace", "secrex\x7ft\r", "secret", nil},
		{"ctrl-h", "secrex\x08t\r", "secret", nil},
		{"backspace on an empty line", "\x7f\x7fa\r", "a", nil},
		{"backspace removes a whole character", "pä\x7fa\r", "pa", nil},
		{"ctrl-u", "wrong\x15right\r", "right", nil},
		{"ctrl-c", "abc\x03", "", ErrCanceled},
		{"ctrl-d on an empty line", "\x04", "", ErrCanceled},
		{"ctrl-d in a line is ignored", "ab\x04c\r", "abc", nil},
		{"arrow keys are ignored", "a\x1b[Db\x1b[A\x1bOCc\r", "abc", nil},
		{"escape and the character after it", "a\x1bxb\r", "ab", nil},
		{"control bytes are dropped", "a\x00\x01b\r", "ab", nil},
		{"spaces are kept", "correct horse battery\r", "correct horse battery", nil},
		{"too long", strings.Repeat("x", MaxLen+1) + "\r", "", ErrTooLong},
		{"exactly the maximum", strings.Repeat("x", MaxLen) + "\r", strings.Repeat("x", MaxLen), nil},
		{"input ends", "abc", "", io.EOF},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			got, err := Read(strings.NewReader(tt.input), &out, "Password: ")
			if got != tt.want || !errors.Is(err, tt.err) {
				t.Errorf("Read = %q, %v, want %q, %v", got, err, tt.want, tt.err)
			}
			// The prompt and the line end are all that was written: the
			// input must not be echoed.
			if want := "Password: \r\n"; out.String() != want {
				t.Errorf("wrote %q, want %q", out.String(), want)
			}
		})
	}
}

// TestCRLF is user add on a terminal that sends CR LF: the shell took the CR of
// the command, and its LF and the ones after the passwords are no input.
func TestCRLF(t *testing.T) {
	in := strings.NewReader("\n" + strings.Repeat("secret\r\n", 2))
	for _, prompt := range []string{"New: ", "Repeat: "} {
		if got, err := Read(in, io.Discard, prompt); got != "secret" || err != nil {
			t.Errorf("%s%q, %v, want the password", prompt, got, err)
		}
	}
	if rest, _ := io.ReadAll(in); string(rest) != "\n" {
		t.Errorf("%q is left for the shell, want the last LF only", rest)
	}
}

func TestReadWriteError(t *testing.T) {
	if _, err := Read(strings.NewReader("x\r"), failWriter{}, "p"); err == nil {
		t.Error("a failing writer went unnoticed")
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("broken") }

func FuzzRead(f *testing.F) {
	for _, s := range []string{"abc\r", "\x1b[", "\x1b", "\x7f\x7f", "\x15\x15", "ä\x7f"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		var out bytes.Buffer
		got, err := Read(bytes.NewReader(in), &out, "")
		if err == nil && len(got) > MaxLen {
			t.Fatalf("returned %d bytes", len(got))
		}
		if out.String() != "\r\n" {
			t.Fatalf("wrote %q: the input was echoed", out.Bytes())
		}
	})
}
