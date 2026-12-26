// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import "errors"

// errNoPort is returned for a frame sent when no port is the management
// interface.
var errNoPort = errors.New("net: no port to send on")

// frameDev is a port's MAC as the mux uses it.
type frameDev interface {
	EthPoll(buf []byte) (int, int, error)
	SendOffsetEthFrame(frame []byte) error
	MaxFrameSizeAndOffset() (int, int)
	// Discard drains the frames on the receive ring.
	Discard(buf []byte)
}

// mux is the frame device of the one network stack. It moves the frames of
// the port that the selector names and keeps draining the other, whose NC-SI
// control frames the sideband needs.
type mux struct {
	mac   [6]byte
	sel   *Selector
	ports []frameDev
	scrap []byte
}

func newMux(mac [6]byte, sel *Selector, ports []frameDev) *mux {
	return &mux{mac: mac, sel: sel, ports: ports, scrap: make([]byte, 2048)}
}

// HardwareAddr6 returns the address of the stack.
func (m *mux) HardwareAddr6() ([6]byte, error) { return m.mac, nil }

// SetEthRecvHandler is unsupported, the ports are polled.
func (m *mux) SetEthRecvHandler(func([]byte)) {}

// MaxFrameSizeAndOffset returns what the first port says: all are MACs of one
// kind.
func (m *mux) MaxFrameSizeAndOffset() (int, int) { return m.ports[0].MaxFrameSizeAndOffset() }

// active returns the device of the active port, nil if it is not there.
func (m *mux) active() frameDev {
	if a := m.sel.Active(); a < len(m.ports) {
		return m.ports[a]
	}
	return nil
}

// SendOffsetEthFrame sends on the active port.
func (m *mux) SendOffsetEthFrame(frame []byte) error {
	p := m.active()
	if p == nil {
		return errNoPort
	}
	return p.SendOffsetEthFrame(frame)
}

// EthPoll receives a frame from the active port and drains the others.
func (m *mux) EthPoll(buf []byte) (int, int, error) {
	act := m.active()
	for _, p := range m.ports {
		if p != act {
			p.Discard(m.scrap)
		}
	}
	if act == nil {
		return 0, 0, nil
	}
	return act.EthPoll(buf)
}
