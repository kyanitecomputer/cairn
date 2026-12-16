// Package watchdog runs the SoC watchdog timer of the MJ11-EC1 BMC as a
// supervised service: the timer resets the BMC unless the service keeps
// restarting it, which stops when the runtime or the supervision tree hangs.
package watchdog

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/usbarmory/tamago/soc/aspeed/wdt"
)

// Default timing, the interval leaves room for several missed restarts.
const (
	DefaultTimeout  = 30 * time.Second
	DefaultInterval = 5 * time.Second
)

// Timer is the watchdog timer hardware.
type Timer interface {
	Start(timeout time.Duration, mode wdt.ResetMode)
	Kick()
	Remaining() time.Duration
}

// Watchdog restarts a timer periodically.
type Watchdog struct {
	Timer    Timer
	Timeout  time.Duration
	Interval time.Duration

	paused atomic.Bool
}

// New returns a watchdog with the default timing.
func New(t Timer) *Watchdog {
	return &Watchdog{Timer: t, Timeout: DefaultTimeout, Interval: DefaultInterval}
}

// Run arms the timer and restarts it every interval until the context ends,
// the timer stays armed then. It also returns when the timer was not armed.
func (w *Watchdog) Run(ctx context.Context) error {
	w.Timer.Start(w.Timeout, wdt.ResetSoC)

	tick := time.NewTicker(w.Interval)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			if !w.paused.Load() {
				w.Timer.Kick()
			}
		}
	}
}

// Pause stops restarting the timer, the BMC resets after the timeout. It
// exists to test the watchdog.
func (w *Watchdog) Pause() {
	w.paused.Store(true)
}

// Remaining returns the time left before the timer resets the BMC.
func (w *Watchdog) Remaining() time.Duration {
	return w.Timer.Remaining()
}
