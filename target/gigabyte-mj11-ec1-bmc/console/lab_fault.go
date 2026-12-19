// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && lab

package console

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"

	"src.kyanite.computer/core/console"
)

func init() {
	labCommands = append(labCommands, func(opt Options) console.Command {
		lab, _ := opt.Lab.(*LabOptions) // nil if the lab services were not set up: the faults then say so
		return faultCmd(opt, lab)
	})
}

// LabOptions is what the lab build's commands operate on, which main sets up
// together with the fault service and passes as Options.Lab.
type LabOptions struct {
	// Faults runs the faults that the console injects.
	Faults *Faults
	// Stall blocks the supervisor loop for a while.
	Stall func(time.Duration) error
}

// stallDefault is how long fault stall-root blocks the supervisor loop: more
// than the watchdog timeout, so that the BMC resets.
const stallDefault = 60 * time.Second

// nilByte is a nil pointer that the compiler cannot see through.
var nilByte *byte

// Faults is the supervised service in which the console injects faults, so
// that they hit a child the supervisor watches and name it in the traceback.
type Faults struct {
	next chan func()
}

// NewFaults returns the fault service.
func NewFaults() *Faults { return &Faults{next: make(chan func())} }

// Name returns the service name.
func (*Faults) Name() string { return "faults" }

// Start runs the injected faults, one after the other, until ctx is done.
func (f *Faults) Start(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case fault := <-f.next:
			fault()
		}
	}
}

// inject hands fault to the service, which runs it on its own goroutine.
func (f *Faults) inject(fault func()) error {
	select {
	case f.next <- fault:
		return nil
	case <-time.After(time.Second):
		return errors.New("the fault service is not running")
	}
}

// stormMax bounds the failures of fault storm, which stops at the supervisor's
// restart limit long before.
const stormMax = 20

// storm fails the child again each time it is back, until the supervisor
// gives up on it or stormMax is reached.
func (f *Faults) storm() {
	for range stormMax {
		_ = f.inject(func() { panic("injected storm") }) // a refused injection means the child is in backoff: try again
	}
}

const faultUsage = "usage: fault panic-child|goexit-child|nilderef|storm|stall-root [seconds]|hang|fatal|exit|panic-unguarded"

// faultCmd implements fault: the fault injection of the resilience tests. What
// each fault should do:
//
//	panic-child, goexit-child, nilderef: the supervisor contains it and
//	             restarts the child
//	storm:       the child fails until the supervisor's restart limit trips,
//	             the supervision tree fails, the crash is recorded and the BMC resets
//	stall-root:  the watchdog resets the BMC, the record shows no crash
//	hang:        the same, for a CPU that never yields
//	fatal, exit, panic-unguarded: the runtime cannot recover, the crash is
//	             recorded and the BMC resets
func faultCmd(opt Options, lab *LabOptions) console.Command {
	if lab == nil {
		lab = &LabOptions{Faults: NewFaults(), Stall: func(time.Duration) error { return errors.New("no supervisor to stall") }}
	}
	return console.Command{
		Name: "fault",
		Help: "fault panic-child|goexit-child|nilderef|storm|stall-root|hang|fatal|exit|panic-unguarded — inject a fault",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"panic-child", "goexit-child", "nilderef", "storm", "stall-root", "hang", "fatal", "exit", "panic-unguarded"}
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			if len(args) == 0 {
				return faultUsage, nil
			}
			switch args[0] {
			case "panic-child":
				return "panic injected in the child faults", lab.Faults.inject(func() { panic("injected fault") })
			case "goexit-child":
				return "runtime.Goexit injected in the child faults", lab.Faults.inject(runtime.Goexit)
			case "stall-root":
				d := stallDefault
				if len(args) == 2 {
					sec, err := strconv.Atoi(args[1])
					if err != nil || sec < 1 {
						return faultUsage, nil
					}
					d = time.Duration(sec) * time.Second
				}
				if err := lab.Stall(d); err != nil {
					return "", err
				}
				return fmt.Sprintf("the supervisor loop is blocked for %s, the watchdog expires in %s",
					d, opt.Watchdog.Remaining().Round(time.Second)), nil
			case "nilderef":
				return "nil dereference injected in the child faults",
					lab.Faults.inject(func() { _ = *nilByte })
			case "storm":
				go lab.Faults.storm() // the console has to answer meanwhile, and the child restarts slowly
				return "the child faults fails repeatedly until the restart limit of the supervisor trips", nil
			case "hang":
				return "the CPU hangs in the child faults, the watchdog expires",
					lab.Faults.inject(func() {
						for { //nolint:revive,staticcheck // the fault is a CPU that never yields, so the watchdog has to expire
						}
					})
			case "fatal":
				return "unlock of an unlocked mutex in the child faults",
					lab.Faults.inject(func() {
						var mu sync.Mutex
						mu.Unlock()
					})
			case "exit":
				return "os.Exit(3) in the child faults", lab.Faults.inject(func() { os.Exit(3) })
			case "panic-unguarded":
				time.AfterFunc(0, func() { panic("injected panic in a goroutine of the runtime timer") })
				return "panic injected in a timer callback, which the supervisor does not guard", nil
			}
			return faultUsage, nil
		},
	}
}
