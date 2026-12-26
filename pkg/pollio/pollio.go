// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package pollio makes a serial console of a UART that is polled.
package pollio

import (
	"io"
	"time"
)

// pause is the time between two looks at an idle UART. At 115200 baud its FIFO
// of 16 bytes takes longer to fill.
const pause = time.Millisecond

// UART is what a polled UART can do.
type UART interface {
	// Rx returns the next byte, and false if there is none.
	Rx() (byte, bool)
	// Write sends all of b.
	Write(b []byte)
}

// New returns the console on u. Its Read waits for a byte.
func New(u UART) io.ReadWriter { return console{u} }

type console struct{ u UART }

func (c console) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	for {
		if k, ok := c.u.Rx(); ok {
			b[0] = k
			return 1, nil
		}
		time.Sleep(pause)
	}
}

func (c console) Write(b []byte) (int, error) {
	c.u.Write(b)
	return len(b), nil
}
