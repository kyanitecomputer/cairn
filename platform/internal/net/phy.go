// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"errors"
	"slices"

	"src.kyanite.computer/aspeed-go/hal/an8801r"
	"src.kyanite.computer/aspeed-go/hal/rtl8211e"
)

var errNoPHY = errors.New("no PHY answers on the MDIO bus")

// phyDriver makes a PHY that this package can drive.
type phyDriver struct {
	name string
	open func(bus rtl8211e.MDIOBus, addr uint8) PHY
}

// genericPHY drives a PHY that has no driver, with its strapped RGMII delays.
var genericPHY = phyDriver{"generic", func(bus rtl8211e.MDIOBus, addr uint8) PHY {
	return &rtl8211e.Device{MDIO: bus, Addr: addr, Generic: true}
}}

// phyDrivers has the drivers by the identifier that the PHY reports.
var phyDrivers = map[uint32]phyDriver{
	rtl8211e.PHYID: {"RTL8211E", func(bus rtl8211e.MDIOBus, addr uint8) PHY {
		return &rtl8211e.Device{MDIO: bus, Addr: addr}
	}},
	an8801r.PHYID: {"AN8801R", func(bus rtl8211e.MDIOBus, addr uint8) PHY {
		return &airoha{dev: an8801r.Device{MDIO: bus, Addr: addr}}
	}},
}

// driverOf returns the driver of a PHY.
func driverOf(id uint32) phyDriver {
	if d, known := phyDrivers[id]; known {
		return d
	}
	return genericPHY
}

// selectPHY picks the PHY to drive from those that a scan found, one with a
// driver of its own if there is any. A PHY answers at the address of its strap
// pins and, as every PHY on a bus may, at the broadcast address 0. The strapped
// one is the one to use: address 0 would also answer for a second PHY, and a
// write to it reaches them all. Address 0 is only chosen when nothing else
// answers.
func selectPHY(found []rtl8211e.Entry) (rtl8211e.Entry, bool) {
	if len(found) == 0 {
		return rtl8211e.Entry{}, false
	}
	return slices.MaxFunc(found, func(a, b rtl8211e.Entry) int {
		return phyRank(a) - phyRank(b)
	}), true
}

func phyRank(e rtl8211e.Entry) int {
	rank := 0
	if _, known := phyDrivers[e.ID]; known {
		rank += 2
	}
	if e.Addr != 0 {
		rank++
	}
	return rank
}

// openPHY returns the PHY to drive of those that were found.
func openPHY(bus rtl8211e.MDIOBus, found []rtl8211e.Entry) (PHY, PHYInfo, error) {
	e, ok := selectPHY(found)
	if !ok {
		return nil, PHYInfo{}, errNoPHY
	}
	return driverOf(e.ID).open(bus, e.Addr), PHYInfo(e), nil
}

// airoha is an AN8801R. The mode of its RGMII side has to follow the speed of
// the link.
type airoha struct {
	dev  an8801r.Device
	link an8801r.Link // what the PHY is set to
}

// Reset implements [PHY].
func (p *airoha) Reset() error {
	p.link = an8801r.Link{}
	if err := p.dev.InitRGMIIID(); err != nil {
		return err
	}
	return p.dev.InitLEDs()
}

// StartAutoNegotiation implements [PHY]. The PHY advertises every mode after a
// reset.
func (p *airoha) StartAutoNegotiation() error { return p.dev.RestartAutoNegotiation() }

// Status implements [PHY].
func (p *airoha) Status() (rtl8211e.Status, error) {
	l, up, err := p.dev.Status()
	if err != nil || !up {
		return rtl8211e.Status{}, err
	}
	if l != p.link {
		if err := p.dev.ApplyLinkSpeed(l); err != nil {
			return rtl8211e.Status{}, err
		}
		p.link = l
	}
	return rtl8211e.Status{Up: true, Link: Link(l)}, nil
}
