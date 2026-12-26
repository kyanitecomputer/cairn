// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package net

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"unsafe"

	"src.kyanite.computer/aspeed-go/hal/ftgmac100"
	"src.kyanite.computer/aspeed-go/hal/mdio"
	"src.kyanite.computer/aspeed-go/hal/rtl8211e"
	"src.kyanite.computer/dmtf/ncsi/rbt"
)

// errLinkDown is returned for a frame sent while the link is down.
var errLinkDown = errors.New("net: link down")

// nic is the MAC as the network stack's frame device. It serialises the
// stack's goroutine, the link service and the console, which share the ring
// indices of the driver, and keeps the MAC quiet until the link is up.
type nic struct {
	mu      sync.Mutex
	dev     ftgmac100.Device
	dma     []byte
	started bool
	up      bool
	// tap sees every frame that EthPoll returns.
	tap func(frame []byte)
	// control takes the NC-SI control frames, which never reach the stack.
	control func(frame []byte)
}

// maxPoll bounds the frames one call of EthPoll takes off the ring while it
// sorts out control frames, so that a flood cannot hold the lock for long.
const maxPoll = 16

func newNIC(base uint32, mac [6]byte, dma []byte) *nic {
	return &nic{
		dev: ftgmac100.Device{Base: base, Variant: ftgmac100.VariantAST2500, MAC: mac},
		dma: dma,
	}
}

// SetControl installs the function that takes NC-SI control frames, under the
// lock of the device, so it must not block.
func (n *nic) SetControl(f func(frame []byte)) {
	n.mu.Lock()
	n.control = f
	n.mu.Unlock()
}

// SetLink starts the MAC in the mode of the link, which resets it and its
// rings if it ran in another mode.
func (n *nic) SetLink(l Link) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	link := ftgmac100.Link{SpeedMbps: l.SpeedMbps, FullDuplex: l.FullDuplex}
	if n.started {
		n.up = false
		if err := n.dev.SetLink(link); err != nil {
			return err
		}
		n.up = true
		return nil
	}
	n.dev.Link = link
	addr := uint64(uintptr(unsafe.Pointer(&n.dma[0])))
	if err := n.dev.Init(addr, n.dma); err != nil {
		return err
	}
	n.started, n.up = true, true
	return nil
}

// SetTap installs a function that sees each received frame, under the lock of
// the device, so it must not block.
func (n *nic) SetTap(f func(frame []byte)) {
	n.mu.Lock()
	n.tap = f
	n.mu.Unlock()
}

// errMACStopped is returned for a change that needs a running MAC.
var errMACStopped = errors.New("net: the MAC has not started yet, there is no link")

// Retune runs fn, which changes something that the MAC cannot change while it
// runs, with frames stopped, and starts the MAC again in the mode of the link
// afterwards, also when fn failed.
func (n *nic) Retune(fn func() error) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.started {
		return errMACStopped
	}
	n.up = false
	err := fn()
	if rerr := n.dev.SetLink(n.dev.Link); rerr != nil {
		return errors.Join(err, rerr)
	}
	n.up = true
	return err
}

// LinkDown stops frames from moving.
func (n *nic) LinkDown() {
	n.mu.Lock()
	n.up = false
	n.mu.Unlock()
}

// Stats returns the frame counters, and whether the MAC was started.
func (n *nic) Stats() (ftgmac100.Stats, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.dev.Stats(), n.started
}

// HardwareAddr6 returns the station address.
func (n *nic) HardwareAddr6() ([6]byte, error) {
	return n.dev.MAC, nil
}

// SendOffsetEthFrame queues a frame, or drops it with an error while the link
// is down.
func (n *nic) SendOffsetEthFrame(frame []byte) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.up {
		return errLinkDown
	}
	return n.dev.SendOffsetEthFrame(frame)
}

// SetEthRecvHandler is unsupported, the device is polled.
func (n *nic) SetEthRecvHandler(func([]byte)) {}

// EthPoll receives a frame if one arrived.
func (n *nic) EthPoll(buf []byte) (int, int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.up {
		return 0, 0, nil
	}
	for range maxPoll {
		off, size, err := n.dev.EthPoll(buf)
		if size == 0 || err != nil {
			return off, size, err
		}
		frame := buf[off : off+size]
		if n.control != nil && rbt.IsControl(frame) {
			n.control(frame)
			continue
		}
		if n.tap != nil {
			n.tap(frame)
		}
		return off, size, nil
	}
	return 0, 0, nil
}

// Discard takes the frames that wait on the ring and drops them, after the
// control frames went to their handler. A port that is not the management
// interface still has to be drained.
func (n *nic) Discard(buf []byte) {
	for range maxPoll {
		if _, size, err := n.EthPoll(buf); size == 0 || err != nil {
			return
		}
	}
}

// MaxFrameSizeAndOffset returns the largest frame and the offset a frame has
// in the buffer given to SendOffsetEthFrame.
func (n *nic) MaxFrameSizeAndOffset() (int, int) {
	return n.dev.MaxFrameSizeAndOffset()
}

// phyBus is the MDIO bus of MAC2, shared between the link service and the
// console under a lock because the MAC has one command register for it.
type phyBus struct {
	mu  sync.Mutex
	bus mdio.MACBus

	// lastScan is the scan result that was logged last, so that a PHY that
	// keeps failing later does not repeat it.
	lastScan string
}

func (b *phyBus) Read(phyAddr, devAddr uint8, regAddr uint16) (uint16, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bus.Read(phyAddr, devAddr, regAddr)
}

func (b *phyBus) Write(phyAddr, devAddr uint8, regAddr, value uint16) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bus.Write(phyAddr, devAddr, regAddr, value)
}

// finder returns the Finder of the link service for the configuration: the
// PHY at the configured address, or the RTL8211E that [rtl8211e.Select] picks
// from a scan: its strapped address, not the broadcast alias at 0.
func (b *phyBus) finder(cfg Config) Finder {
	return func() (PHY, PHYInfo, error) {
		if !cfg.PHYScan {
			d := &rtl8211e.Device{MDIO: b, Addr: cfg.PHYAddr}
			if err := d.Probe(); err != nil {
				return nil, PHYInfo{}, err
			}
			id, err := d.ID()
			return d, PHYInfo{Addr: d.Addr, ID: id}, err
		}
		found, err := rtl8211e.Scan(b)
		if err != nil {
			return nil, PHYInfo{}, err
		}
		b.logScan(found)
		if e, ok := rtl8211e.Select(found); ok {
			return &rtl8211e.Device{MDIO: b, Addr: e.Addr}, PHYInfo(e), nil
		}
		return nil, PHYInfo{}, errNoPHY(found)
	}
}

func (b *phyBus) logScan(found []rtl8211e.Entry) {
	desc := noPHYError(found).Error()
	b.mu.Lock()
	repeat := desc == b.lastScan
	b.lastScan = desc
	b.mu.Unlock()
	if repeat {
		return
	}
	for _, e := range found {
		attrs := []any{"addr", e.Addr, "id", fmt.Sprintf("%08x", e.ID)}
		if e.Addr == 0 && len(found) > 1 && found[1].ID == e.ID {
			attrs = append(attrs, "note", "broadcast alias of the PHY at the next address")
		}
		slog.Info("mdio scan", attrs...)
	}
}

// noPHYError says that a scan found no RTL8211E, and what it found instead.
type noPHYError []rtl8211e.Entry

func (e noPHYError) Error() string {
	if len(e) == 0 {
		return "no PHY answers on the MDIO bus"
	}
	msg := "no RTL8211E on the MDIO bus, found"
	for _, p := range e {
		msg += fmt.Sprintf(" %d:%08x", p.Addr, p.ID)
	}
	return msg
}

func errNoPHY(found []rtl8211e.Entry) error { return noPHYError(found) }
