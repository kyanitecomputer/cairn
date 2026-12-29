// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && lab

package ast2500

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"src.kyanite.computer/aspeed-go/hal/gpio"
	"src.kyanite.computer/aspeed-go/hal/scu"
	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/hostpower"
	"src.kyanite.computer/core/console"
)

// pullTime is enough for a pull-up of the board to win, and far less than a host
// needs to notice a button.
const pullTime = 200 * time.Microsecond

// Commands implements [cairn.Commands].
func (h *hostLines) Commands() []console.Command {
	return []console.Command{{
		Name: "pulls",
		Help: "pulls — see what the board pulls the buttons of the host to while nobody drives them",
		Run: func([]string) (string, error) {
			if h.driver == nil || len(h.driver.Buttons()) == 0 {
				return "", bmcdev.ErrPowerUnsupported
			}
			var b strings.Builder
			for _, l := range []struct {
				name   string
				button hostpower.Button
				pair   uint32
			}{{"NMI", hostpower.NMIButton, 1 << 10}, {"reset", hostpower.ResetButton, 1 << 9}, {"power", hostpower.PowerButton, 1 << 8}} {
				var level string
				if err := h.driver.Exclusive(func() (err error) {
					level, err = h.pull(h.cfg.Buttons[l.button]+1, l.pair)
					return err
				}); err != nil {
					return b.String(), err
				}
				fmt.Fprintf(&b, "%-6s %s\n", l.name, level)
			}
			return strings.TrimSuffix(b.String(), "\n"), nil
		},
	}}
}

// pull cuts a pair and leaves the pin of the host open for a moment. The pair
// then is as it was before.
func (h *hostLines) pull(pin gpio.Pin, pair uint32) (string, error) {
	line, err := h.soc.gpios.Line(pin)
	if err != nil {
		return "", err
	}
	unit := scu.Unit{}
	was := unit.Read(scu.PinControl4) & pair
	unit.Update(scu.PinControl4, pair, 0)
	err = line.Release()
	for start := time.Now(); time.Since(start) < pullTime; { //nolint:revive // Sleeping may take longer.
	}
	high, _ := line.IsHigh()
	err = errors.Join(err, line.Drive(true))
	unit.Update(scu.PinControl4, 0, was)
	if high {
		return "high, a reset of the BMC lets go of it", err
	}
	return "LOW, the host sees a press while nobody drives it", err
}
