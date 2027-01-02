// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && lab

package ast2500

import (
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"time"

	"src.kyanite.computer/aspeed-go/hal/gpio"
	"src.kyanite.computer/aspeed-go/hal/scu"
	"src.kyanite.computer/aspeed-go/reg"
	"src.kyanite.computer/cairn/pkg/control"
	"src.kyanite.computer/cairn/platform/ast2500/measure"
	"src.kyanite.computer/core/console"
)

const (
	firstPWMPin gpio.Pin = 104 // N0
	pwmPins     uint32   = 0x88
	pwmControl  uint32   = 0x1e786000
	pwmPorts             = 8
	wdt1Mask    uint32   = 0x1e78501c

	// The level of a pin is sampled this often. At 23 kHz that gives its duty
	// to about 2 %.
	levelSamples = 4000
	// loopTime is enough for the loop to notice that it may not go on.
	loopTime = time.Second
)

var (
	errNoFan     = errors.New("no fan that this image can drive")
	errLoopDrive = errors.New("the loop drives the fan, use fan release first")
	errBlind     = errors.New("taken away by fan blind")
)

// fanLab keeps the loop from driving the fans of a lab image until somebody at the
// console says so.
type fanLab struct {
	d    *measure.Driver
	fans []control.Fan

	auto, blind atomic.Bool
}

func (f *fanLab) wrap(d *measure.Driver, fans []control.Fan) control.Driver {
	f.d, f.fans = d, fans
	return labDriver{d, f}
}

type labDriver struct {
	*measure.Driver
	lab *fanLab
}

// Held implements [control.Holder].
func (l labDriver) Held() bool { return !l.lab.auto.Load() }

// Read implements [control.Driver].
func (l labDriver) Read(s control.Sensor) (int32, error) {
	if s.Kind >= control.TMP75 && l.lab.blind.Load() {
		return 0, errBlind
	}
	return l.Driver.Read(s)
}

const fanUsage = "usage: fan status|auto|duty <percent>|select|release|blind|see"

// Commands implements [cairn.Commands].
func (s *SoC) Commands() []console.Command {
	return append(s.Chip.Commands(), console.Command{
		Name: "fan",
		Help: "fan status|auto|duty <percent>|select|release|blind|see — drive the first fan. It runs at full speed until then",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"status", "auto", "duty", "select", "release", "blind", "see"}
			}
			return nil
		},
		Run: s.fan,
	})
}

func (s *SoC) fan(args []string) (string, error) {
	f := &s.fans
	if f.d == nil || len(f.fans) == 0 {
		return "", errNoFan
	}
	if len(args) == 0 {
		return fanUsage, nil
	}
	pwm := f.fans[0].PWM
	switch {
	case args[0] == "status":
	case args[0] == "auto":
		f.auto.Store(true)
	case args[0] == "release":
		f.auto.Store(false)
		time.Sleep(loopTime)
		if err := f.d.Release(pwm); err != nil {
			return "", err
		}
	case args[0] == "blind":
		f.blind.Store(true)
		return "the temperatures are gone", nil
	case args[0] == "see":
		f.blind.Store(false)
		return "the temperatures are back", nil
	case f.auto.Load():
		return "", errLoopDrive
	case args[0] == "duty" && len(args) == 2:
		duty, err := strconv.Atoi(args[1])
		if err != nil {
			return fanUsage, nil
		}
		if err := f.d.SetDuty(pwm, duty); err != nil {
			return "", err
		}
	case args[0] == "select":
		// The fan may stop: the pin is taken while its output is off.
		if err := f.d.Release(pwm); err != nil {
			return "", err
		}
		regs := reg.Memory{}
		regs.Write(pwmControl, regs.Read(pwmControl)&^(1<<(pwmPorts+pwm)))
		scu.Unit{}.Update(pwmPins, 0, 1<<pwm)
	default:
		return fanUsage, nil
	}
	return s.fanStatus(pwm)
}

func (s *SoC) fanStatus(pwm uint32) (string, error) {
	line, err := s.gpios.Line(firstPWMPin + gpio.Pin(pwm))
	if err != nil {
		return "", err
	}
	high := 0
	for range levelSamples {
		if up, err := line.IsHigh(); err != nil {
			return "", err
		} else if up {
			high++
		}
	}
	regs := reg.Memory{}
	return fmt.Sprintf("pin N%d high for %d %% of the time, SCU88 %#08x, PTCR00 %#08x, PTCR08 %#08x, WDT1C %#08x, loop %t", pwm,
		high*100/levelSamples, scu.Unit{}.Read(pwmPins), regs.Read(pwmControl), regs.Read(pwmControl+8), regs.Read(wdt1Mask), s.fans.auto.Load()), nil
}
