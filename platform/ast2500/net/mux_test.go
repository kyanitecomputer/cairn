// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"bytes"
	"errors"
	"testing"
)

// fakeDev is a port with queued frames.
type fakeDev struct {
	rx        [][]byte
	sent      [][]byte
	discarded int
	polls     int
}

func (d *fakeDev) EthPoll(buf []byte) (int, int, error) {
	d.polls++
	if len(d.rx) == 0 {
		return 0, 0, nil
	}
	n := copy(buf, d.rx[0])
	d.rx = d.rx[1:]
	return 0, n, nil
}

func (d *fakeDev) SendOffsetEthFrame(frame []byte) error {
	d.sent = append(d.sent, bytes.Clone(frame))
	return nil
}

func (d *fakeDev) MaxFrameSizeAndOffset() (int, int) { return 1514, 0 }

func (d *fakeDev) Discard([]byte) {
	d.discarded += len(d.rx)
	d.rx = nil
}

func TestMuxMovesFramesOfTheActivePort(t *testing.T) {
	for _, mode := range []Mode{ModeDedicated, ModeShared} {
		t.Run(mode.String(), func(t *testing.T) {
			a, b := &fakeDev{rx: [][]byte{{1, 1}}}, &fakeDev{rx: [][]byte{{2, 2, 2}}}
			m := newMux([6]byte{2, 0, 0, 0, 0, 1}, NewSelector(mode, newFakeLink(), newFakeLink()), []frameDev{a, b})
			active, idle := a, b
			if mode == ModeShared {
				active, idle = b, a
			}
			buf := make([]byte, 64)
			_, n, err := m.EthPoll(buf)
			want := map[Mode]int{ModeDedicated: 2, ModeShared: 3}[mode]
			if err != nil || n != want || buf[0] != byte(want-1) {
				t.Fatalf("EthPoll = %v, %v: took the frame of the wrong port", buf[:n], err)
			}
			if idle.discarded != 1 || len(idle.rx) != 0 {
				t.Errorf("the idle port was not drained: discarded %d", idle.discarded)
			}
			if err := m.SendOffsetEthFrame([]byte{9}); err != nil || len(active.sent) != 1 || len(idle.sent) != 0 {
				t.Errorf("send: %v, active %d idle %d", err, len(active.sent), len(idle.sent))
			}
			if mac, _ := m.HardwareAddr6(); mac != [6]byte{2, 0, 0, 0, 0, 1} {
				t.Errorf("MAC %x", mac)
			}
			if size, off := m.MaxFrameSizeAndOffset(); size != 1514 || off != 0 {
				t.Errorf("max frame %d, %d", size, off)
			}
			m.SetEthRecvHandler(nil)
		})
	}
}

func TestMuxWithoutTheActivePort(t *testing.T) {
	// A shared selection with no shared port behind it: nothing to send on.
	a := &fakeDev{rx: [][]byte{{1}}}
	m := newMux([6]byte{2}, NewSelector(ModeShared, newFakeLink(), newFakeLink()), []frameDev{a})
	if err := m.SendOffsetEthFrame([]byte{1}); !errors.Is(err, errNoPort) {
		t.Errorf("send: %v", err)
	}
	if _, n, err := m.EthPoll(make([]byte, 8)); n != 0 || err != nil {
		t.Errorf("EthPoll = %d, %v", n, err)
	}
	if a.discarded != 1 {
		t.Error("the only port was not drained")
	}
}

func TestMuxFailoverFollowsTheLink(t *testing.T) {
	d, s := newFakeLink(), newFakeLink()
	a, b := &fakeDev{}, &fakeDev{}
	m := newMux([6]byte{2}, NewSelector(ModeFailover, d, s), []frameDev{a, b})
	send := func() { _ = m.SendOffsetEthFrame([]byte{0}) }
	d.set(true)
	send()
	d.set(false)
	s.set(true)
	send()
	send()
	d.set(true)
	send()
	if len(a.sent) != 2 || len(b.sent) != 2 {
		t.Errorf("dedicated carried %d frames, shared %d", len(a.sent), len(b.sent))
	}
}
