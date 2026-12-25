// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package board

import "src.kyanite.computer/aspeed-go/hal/gpio"

// pinPowerGood is GPIOH0. It is high while the supplies of the host are up,
// seen on the board with the power button.
const pinPowerGood gpio.Pin = 56

// gpios is the only controller, as its lock covers all pins of a register.
var gpios = gpio.New(gpio.DefaultConfig())

// PowerGood returns the input that is high while the host has power.
func PowerGood() *gpio.Line {
	l, err := gpios.Line(pinPowerGood)
	if err != nil {
		panic(err) // the pin is a constant
	}
	return l
}
