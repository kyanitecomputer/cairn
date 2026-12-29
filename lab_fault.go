// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build lab

package cairn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/operator"
)

// An image built with the lab tag can break itself on purpose, so that a test
// sees whether the watchdog and the crash record work.

// lab is what the fault command works with. There is one BMC in an image.
var lab = faults{next: make(chan func())}

func (*BMC) labServices() []operator.Service { return []operator.Service{operator.Permanent(&lab)} }

func (b *BMC) labCommands() []console.Command { return []console.Command{b.faultCommand()} }

// stallDefault is how long fault stall-root blocks the supervisor loop: more
// than the watchdog timeout, so that the BMC resets.
const stallDefault = 60 * time.Second

// nilByte is a nil pointer that the compiler cannot see through.
var nilByte *byte

// faults is the supervised service in which the console injects faults, so
// that they hit a child the supervisor watches and name it in the traceback.
type faults struct {
	next chan func()
}

// Name returns the service name.
func (*faults) Name() string { return "faults" }

// Start runs the injected faults, one after the other, until ctx is done.
func (f *faults) Start(ctx context.Context) error {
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
func (f *faults) inject(fault func()) error {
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
func (f *faults) storm() {
	for range stormMax {
		_ = f.inject(func() { panic("injected storm") }) // a refused injection means the child is in backoff: try again
	}
}

// storedKey is the record that fault stall-writing writes: its number, padded to
// recordSize.
const (
	storedKey  = "lab.fault"
	recordSize = 1024
)

// keepWriting writes numbered records to the store until the BMC resets. It
// reports straight to the console, as the log may drop lines.
func (b *BMC) keepWriting() {
	for n := 1; ; n++ {
		if err := b.store.Set(storedKey, fmt.Appendf(nil, "%*d", recordSize, n)); err != nil {
			_, _ = fmt.Fprintf(b.tty, "write %d failed: %v\r\n", n, err)
			return
		}
		_, _ = fmt.Fprintf(b.tty, "stored %d\r\n", n)
	}
}

// errNoStore is returned by the faults that need the store.
var errNoStore = errors.New("the flash store is not mounted")

// pressed is how long the power button is held before fault pressing crashes the
// BMC, less than it takes to switch the host on.
const pressed = 100 * time.Millisecond

// fatal ends the runtime.
func fatal() {
	var mu sync.Mutex
	mu.Unlock()
}

const faultUsage = "usage: fault panic-child|goexit-child|nilderef|storm|stall-root [seconds]|stall-writing|stored|hang|fatal|exit|panic-unguarded|pressing"

// faultCommand implements fault: the fault injection of the resilience tests. What
// each fault should do:
//
//	panic-child, goexit-child, nilderef: the supervisor contains it and
//	             restarts the child
//	storm:       the child fails until the supervisor's restart limit trips,
//	             the supervision tree fails, the crash is recorded and the BMC resets
//	stall-root:  the watchdog resets the BMC, the record shows no crash
//	stall-writing: the same while the store is written, which must not feed the
//	             watchdog. After the reset, stored prints the last record,
//	             which has to be the last one that was reported
//	hang:        the same, for a CPU that never yields
//	fatal, exit, panic-unguarded: the runtime cannot recover, the crash is
//	             recorded and the BMC resets
//	pressing:    the same while the power button is pressed to switch the host
//	             on, which has to be on afterwards
func (b *BMC) faultCommand() console.Command {
	return console.Command{
		Name: "fault",
		Help: "fault panic-child|goexit-child|nilderef|storm|stall-root|stall-writing|stored|hang|fatal|exit|panic-unguarded|pressing — inject a fault",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"panic-child", "goexit-child", "nilderef", "storm", "stall-root", "stall-writing", "stored", "hang", "fatal", "exit", "panic-unguarded", "pressing"}
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			if len(args) == 0 {
				return faultUsage, nil
			}
			switch args[0] {
			case "panic-child":
				return "panic injected in the child faults", lab.inject(func() { panic("injected fault") })
			case "goexit-child":
				return "runtime.Goexit injected in the child faults", lab.inject(runtime.Goexit)
			case "stall-root":
				d := stallDefault
				if len(args) == 2 {
					sec, err := strconv.Atoi(args[1])
					if err != nil || sec < 1 {
						return faultUsage, nil
					}
					d = time.Duration(sec) * time.Second
				}
				if err := b.op.Stall(context.Background(), d); err != nil {
					return "", err
				}
				return fmt.Sprintf("the supervisor loop is blocked for %s", d), nil
			case "stall-writing":
				if !b.kept {
					return "", errNoStore
				}
				if err := b.op.Stall(context.Background(), stallDefault); err != nil {
					return "", err
				}
				go b.keepWriting()
				return "the supervisor loop is blocked while the store is written", nil
			case "stored":
				if !b.kept {
					return "", errNoStore
				}
				val, err := b.store.Get(storedKey)
				if err != nil {
					return "", err
				}
				return "last record " + strings.TrimSpace(string(val)), nil
			case "nilderef":
				return "nil dereference injected in the child faults",
					lab.inject(func() { _ = *nilByte })
			case "storm":
				go lab.storm() // the console has to answer meanwhile, and the child restarts slowly
				return "the child faults fails repeatedly until the restart limit of the supervisor trips", nil
			case "hang":
				return "the CPU hangs in the child faults, the watchdog expires",
					lab.inject(func() {
						for { //nolint:revive,staticcheck // the fault is a CPU that never yields, so the watchdog has to expire
						}
					})
			case "fatal":
				return "unlock of an unlocked mutex in the child faults", lab.inject(fatal)
			case "pressing":
				err := b.power(context.Background(), bmcdev.PowerRequest{Action: bmcdev.ActionOn, Actor: "fault"})
				if err != nil {
					return "", err
				}
				if b.host.Power() != bmcdev.PoweringOn {
					return "", errors.New("the host is on already, so no button is pressed")
				}
				time.AfterFunc(pressed, fatal)
				return "the runtime crashes while the power button is pressed", nil
			case "exit":
				return "os.Exit(3) in the child faults", lab.inject(func() { os.Exit(3) })
			case "panic-unguarded":
				time.AfterFunc(0, func() { panic("injected panic in a goroutine of the runtime timer") })
				return "panic injected in a timer callback, which the supervisor does not guard", nil
			}
			return faultUsage, nil
		},
	}
}
