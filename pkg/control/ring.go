// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package control

import (
	"encoding/binary"
	"errors"

	"google.golang.org/protobuf/proto"

	schemav1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

// The memory between the two cores, in bytes. All words are little endian, and
// every word is written by one side only:
//
//	0x0000  magic, version of this layout
//	0x0020  main core: head of the ring to the auxiliary core, tail of the other
//	0x0040  auxiliary core: head of the ring to the main core, tail of the other
//	0x0080  32 slots of 128 bytes to the auxiliary core
//	0x1080  32 slots of 128 bytes to the main core
//
// Heads and tails count messages and wrap around at 2^32. A slot is the length
// of the message and the message, an IpcEnvelope.
const (
	magic         = 0x4c54434b // "KCTL"
	layoutVersion = 1

	mainWords = 0x20
	auxWords  = 0x40
	slotStart = 0x80
	slots     = 32
	slotSize  = 128
	maxFrame  = slotSize - 4

	// MemorySize is how many bytes a [Core] has to share.
	MemorySize = slotStart + 2*slots*slotSize
)

var (
	errRing = errors.New("the shared memory is damaged")
	errFull = errors.New("the ring is full")
)

// Memory is memory that both cores reach. Offsets are in bytes and multiples
// of four, words are little endian in memory. The other core has to see the
// stores in their order, and none may stay in a cache.
type Memory interface {
	Load(offset int) uint32
	Store(offset int, word uint32)
}

// rings is one side of the shared memory.
type rings struct {
	mem       Memory
	mine, his int // offsets of the words of each side
	tx, rx    int // offsets of the slots
}

func mainRings(m Memory) *rings {
	return &rings{mem: m, mine: mainWords, his: auxWords, tx: slotStart, rx: slotStart + slots*slotSize}
}

// clear makes both rings empty, while the auxiliary core stands still.
func (r *rings) clear() {
	r.mem.Store(0, 0)
	for _, o := range []int{mainWords, mainWords + 4, auxWords, auxWords + 4} {
		r.mem.Store(o, 0)
	}
	r.mem.Store(4, layoutVersion)
	r.mem.Store(0, magic)
}

// valid reports whether the memory holds rings.
func (r *rings) valid() bool { return r.mem.Load(0) == magic && r.mem.Load(4) == layoutVersion }

// send puts a message into the ring to the other side.
func (r *rings) send(m *schemav1.IpcEnvelope) error {
	frame, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	if len(frame) == 0 || len(frame) > maxFrame {
		return errRing
	}
	head := r.mem.Load(r.mine)
	switch used := head - r.mem.Load(r.his+4); {
	case used > slots:
		return errRing
	case used == slots:
		return errFull
	}
	slot := r.tx + int(head%slots)*slotSize
	r.mem.Store(slot, uint32(len(frame)))
	frame = append(frame, 0, 0, 0)
	for i := 0; i+4 <= len(frame); i += 4 {
		r.mem.Store(slot+4+i, binary.LittleEndian.Uint32(frame[i:]))
	}
	r.mem.Store(r.mine, head+1)
	return nil
}

// receive takes the next message of the other side, nil if there is none.
func (r *rings) receive() (*schemav1.IpcEnvelope, error) {
	tail, head := r.mem.Load(r.mine+4), r.mem.Load(r.his)
	switch {
	case head == tail:
		return nil, nil
	case head-tail > slots:
		return nil, errRing
	}
	slot := r.rx + int(tail%slots)*slotSize
	length := r.mem.Load(slot)
	if length == 0 || length > maxFrame {
		return nil, errRing
	}
	var frame [maxFrame]byte
	for i := 0; i < int(length); i += 4 {
		binary.LittleEndian.PutUint32(frame[i:], r.mem.Load(slot+4+i))
	}
	r.mem.Store(r.mine+4, tail+1)
	m := new(schemav1.IpcEnvelope)
	if err := proto.Unmarshal(frame[:length], m); err != nil {
		return nil, errRing
	}
	return m, nil
}
