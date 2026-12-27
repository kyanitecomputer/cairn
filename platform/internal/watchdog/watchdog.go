// Package watchdog arms the watchdog timer of the SoC and hands
// it to the watchdog feeder of core/watchdog: the timer resets the BMC unless
// the feeder keeps restarting it, which it only does while the supervisor loop
// is alive.
package watchdog

import (
	"sync/atomic"
	"time"

	"github.com/usbarmory/tamago/soc/aspeed/wdt"
)

// DefaultTimeout is how long the BMC may go without a restart of the timer
// before it resets. The feeder checks every sixth of it.
const DefaultTimeout = 30 * time.Second

// Hardware is the watchdog timer.
type Hardware interface {
	Start(timeout time.Duration, mode wdt.ResetMode)
	Kick()
	Remaining() time.Duration
}

// Timer is an armed watchdog timer, as core/watchdog wants it.
type Timer struct {
	hw      Hardware
	timeout time.Duration
	fed     atomic.Bool // the feeder has taken over
}

// Arm starts the hardware to reset the SoC after timeout and returns the timer.
// Arm it at the start of main, so that the boot is covered as well.
func Arm(hw Hardware, timeout time.Duration) *Timer {
	hw.Start(timeout, wdt.ResetSoC)
	return &Timer{hw: hw, timeout: timeout}
}

// Kick restarts the countdown. The feeder calls it.
func (t *Timer) Kick() {
	t.fed.Store(true)
	t.hw.Kick()
}

// BootKick restarts the countdown for a long step of the boot, until the feeder
// has taken over. Later it does nothing, as it would keep a BMC alive whose
// supervisor stands still.
func (t *Timer) BootKick() {
	if !t.fed.Load() {
		t.hw.Kick()
	}
}

// Timeout returns the time the timer was armed with.
func (t *Timer) Timeout() time.Duration { return t.timeout }

// Remaining returns the time left before the timer resets the BMC.
func (t *Timer) Remaining() time.Duration { return t.hw.Remaining() }
