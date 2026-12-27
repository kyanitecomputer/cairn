// Package crash records how the MJ11-EC1 BMC dies, in the RAM that its
// watchdog reset leaves alone (core/crashrec), and finds the record after the
// next boot.
package ast2500

import "io"

// Tee collects what the runtime prints, a byte at a time and possibly while it
// is crashing, into lines for a writer. It neither allocates nor blocks.
//
// Concurrent calls are not synchronised: the runtime prints from one goroutine
// at a time while it crashes, which is the output that matters.
type Tee struct {
	w   io.Writer
	buf [256]byte
	n   int
}

// NewTee returns a tee that writes a line at a time to w.
func NewTee(w io.Writer) *Tee { return &Tee{w: w} }

// Put adds a byte, and writes the line when it ends or the buffer is full.
func (t *Tee) Put(c byte) {
	t.buf[t.n] = c
	t.n++
	if c == '\n' || t.n == len(t.buf) {
		t.Flush()
	}
}

// Flush writes what is buffered, a line that did not end yet.
func (t *Tee) Flush() {
	if t.n == 0 {
		return
	}
	n := t.n
	t.n = 0
	_, _ = t.w.Write(t.buf[:n])
}
