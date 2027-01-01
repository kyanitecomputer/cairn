// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package hostcom is the line to COM1 of the host on an AST2500. UART4 listens to
// what the host sends, and can send in place of the connector on the board.
package hostcom

import (
	"errors"

	"src.kyanite.computer/aspeed-go/hal/scu"
	"src.kyanite.computer/aspeed-go/hal/uart"
	"src.kyanite.computer/aspeed-go/hal/uartroute"
	"src.kyanite.computer/aspeed-go/reg"
)

// IRQ is the interrupt of UART4 (AST2500 datasheet v1.8, "Interrupt Sources").
const IRQ = 34

const number = 4 // UART4

// Driver is the line. It is the driver of package hostconsole.
type Driver struct {
	*uart.Port
	router uartroute.Router
}

// Open gives the input of the host back to the connector, which an earlier run may
// have taken, and starts to listen. The caller has to route [IRQ] to the Interrupt
// of the driver. regs overrides access to the registers, for tests.
func Open(received func(data []byte, lost bool), unit scu.Unit, regs reg.Registers) (*Driver, error) {
	d := &Driver{router: uartroute.Router{Registers: regs}}
	routeErr := d.TakeInput(false)
	var err error
	d.Port, err = uart.Open(uart.PortConfig{Number: number, Received: received, SCU: unit, Registers: regs})
	if err = errors.Join(routeErr, err); err != nil {
		return nil, err
	}
	return d, nil
}

// TakeInput makes the host listen to the BMC, or to the connector.
func (d *Driver) TakeInput(take bool) error {
	if take {
		return d.router.Connect(uartroute.BMC)
	}
	return d.router.Connect(uartroute.Pins)
}
