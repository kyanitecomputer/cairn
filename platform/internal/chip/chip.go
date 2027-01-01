// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

// Package chip is what every chip does the same way: the console, the watchdog,
// the crash record and the reset. A platform embeds [Chip] and adds what only its
// chip has.
package chip

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"runtime/goos"
	"time"

	"github.com/usbarmory/tamago/soc/aspeed/wdt"

	"src.kyanite.computer/cairn/pkg/pollio"
	"src.kyanite.computer/cairn/platform/internal/crash"
	"src.kyanite.computer/cairn/platform/internal/flashidle"
	"src.kyanite.computer/cairn/platform/internal/watchdog"
	"src.kyanite.computer/core/crashrec"
	corewatchdog "src.kyanite.computer/core/watchdog"
)

// recordSize is the part of the retained memory that holds the crash record.
const recordSize = 64 << 10

// Hardware is what the package uses of a chip.
type Hardware struct {
	// UART is the console. Writing to it goes past the runtime's output, so
	// that the log is not mistaken for the output of a crash.
	UART pollio.UART
	// Watchdog is the timer that guards Cairn and resets the chip.
	Watchdog interface {
		watchdog.Hardware
		Reset(mode wdt.ResetMode)
	}
	// Flash is the boot flash, without its watchdog.
	Flash flashidle.Flash
	// TakeReset says why the chip started, and forgets it, so that the next
	// reset shows only its own cause.
	TakeReset func() crashrec.Reset
	// RNGError says why the random number generator does not work, and
	// SampleRNG returns a raw sample of it.
	RNGError  func() error
	SampleRNG func() uint32
}

// Config is what the board says.
type Config struct {
	// Retained is memory that survives a reset, for the crash record.
	Retained []byte
	// ConsoleTee makes the runtime pass on everything it prints.
	ConsoleTee func(func(byte))
	// WatchdogTimeout is how long the BMC may stand still. The default is
	// [watchdog.DefaultTimeout].
	WatchdogTimeout time.Duration
	// MemoryLimit is the soft limit of the heap in bytes.
	MemoryLimit int64
}

// Chip is a chip that runs Cairn.
type Chip struct {
	hw  Hardware
	cfg Config
	tty io.ReadWriter

	// Set by Start.
	dog   *watchdog.Timer
	crash *crashrec.Store
	prev  crashrec.Previous

	beforeReset []func()
}

// New returns the chip. It touches no hardware.
func New(hw Hardware, cfg Config) *Chip {
	if cfg.WatchdogTimeout <= 0 {
		cfg.WatchdogTimeout = watchdog.DefaultTimeout
	}
	hw.Flash.Watchdog = timer{hw.Watchdog}
	return &Chip{hw: hw, cfg: cfg, tty: pollio.New(hw.UART)}
}

// BeforeReset adds something that every reset that Cairn makes does first, such as
// letting go of the lines to the host. It also runs after a crash, so fn must not
// allocate, lock or wait. Call it before the services start.
func (c *Chip) BeforeReset(fn func()) { c.beforeReset = append(c.beforeReset, fn) }

// timer is the watchdog as the wait for the flash uses it.
type timer struct{ watchdog.Hardware }

func (t timer) Start(timeout time.Duration) { t.Hardware.Start(timeout, wdt.ResetSoC) }

// Start implements [cairn.Starter]. The watchdog is armed first, so that a hang
// during the boot is caught, and the crash record next, so that a crash during
// it is kept.
func (c *Chip) Start() {
	c.dog = watchdog.Arm(c.hw.Watchdog, c.cfg.WatchdogTimeout)
	c.record()
}

// Console implements [cairn.Platform].
func (c *Chip) Console() io.ReadWriter { return c.tty }

// Entropy implements [cairn.Platform].
func (c *Chip) Entropy() error { return c.hw.RNGError() }

// Watchdog implements [cairn.Platform].
func (c *Chip) Watchdog() corewatchdog.Timer { return c.dog }

// Dog returns the armed watchdog, nil before Start.
func (c *Chip) Dog() *watchdog.Timer { return c.dog }

// MemoryLimit implements [cairn.Platform].
func (c *Chip) MemoryLimit() int64 { return c.cfg.MemoryLimit }

// Boot implements [cairn.Vitals].
func (c *Chip) Boot() string {
	return fmt.Sprintf("#%d, reset by %s", c.crash.Boot(), crash.ResetWords(c.crash.Reset()))
}

// PowerLost implements [cairn.PowerMemory].
func (c *Chip) PowerLost() bool { return c.crash.Reset().Reason == crashrec.ReasonPowerOn }

// record opens the crash record, and from then on records what the runtime
// prints into it. It resets the chip when the runtime exits, which a fatal
// error, an unrecovered panic or an exit of a dependency ends in, so that the
// BMC does not hang until the watchdog expires. A crash before it leaves no
// record.
func (c *Chip) record() {
	mem := c.cfg.Retained
	store, prev, err := crashrec.Open(mem[:min(recordSize, len(mem))], crashrec.Config{Reset: c.hw.TakeReset()})
	if err != nil {
		panic(err) // the region is a constant of the board
	}
	c.crash, c.prev = store, prev

	tee := crash.NewTee(store.Writer())
	c.cfg.ConsoleTee(tee.Put)
	goos.Exit = func(int32) {
		tee.Flush()
		store.Exited()
		c.reset()
	}
}

// Report implements [cairn.Starter].
func (c *Chip) Report(w io.Writer) {
	c.crash.Report(context.Background(), slog.Default(), w, c.prev)
	c.prev = crashrec.Previous{}
}

// Fail implements [cairn.Platform]. It records the stacks of all goroutines, to
// show what the supervisor could not stop, and resets the chip. The watchdog
// would do that as well once its feeder is gone, only later.
func (c *Chip) Fail(err error) {
	c.crash.Exited()
	stacks := make([]byte, recordSize/2)
	stacks = stacks[:runtime.Stack(stacks, true)]
	w := c.crash.Writer()
	fmt.Fprintf(w, "supervisor failed: %v\n\n", err)
	_, _ = w.Write(stacks)
	c.reset()
}

// Restart implements [cairn.Restarter]. The next boot reports it as deliberate.
func (c *Chip) Restart() {
	c.crash.Restart()
	c.reset()
}

// reset leaves the boot flash idle, resets the chip through the watchdog and
// waits for it. An erase that runs delays the reset by a second at most, a chip
// that hangs by three. Every reset cairn makes comes through here, as a boot
// from a busy flash may hang for good. It cannot allocate, as a crash ends here.
func (c *Chip) reset() {
	for _, fn := range c.beforeReset {
		fn()
	}
	c.hw.Flash.Wait()
	c.hw.Watchdog.Reset(wdt.ResetSoC)
	for { //nolint:revive,staticcheck // park the CPU until the watchdog reset lands
	}
}
