// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package pollio_test

import (
	"testing"

	"src.kyanite.computer/cairn/pkg/pollio"
)

// uart has a byte only at every third look.
type uart struct {
	in, out []byte
	looks   int
}

func (u *uart) Rx() (byte, bool) {
	u.looks++
	if u.looks%3 != 0 || len(u.in) == 0 {
		return 0, false
	}
	b := u.in[0]
	u.in = u.in[1:]
	return b, true
}

func (u *uart) Write(b []byte) { u.out = append(u.out, b...) }

func TestConsole(t *testing.T) {
	u := &uart{in: []byte("ok")}
	c := pollio.New(u)
	if n, err := c.Read(nil); n != 0 || err != nil {
		t.Errorf("empty read = %d, %v", n, err)
	}
	buf := make([]byte, 8)
	for _, want := range []byte("ok") {
		if n, err := c.Read(buf); n != 1 || err != nil || buf[0] != want {
			t.Errorf("read = %d, %v, %q; want %q", n, err, buf[0], want)
		}
	}
	if n, err := c.Write([]byte("hello")); n != 5 || err != nil || string(u.out) != "hello" {
		t.Errorf("write = %d, %v, sent %q", n, err, u.out)
	}
}
