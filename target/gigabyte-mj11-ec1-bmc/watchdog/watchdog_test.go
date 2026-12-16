package watchdog

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/usbarmory/tamago/soc/aspeed/wdt"
)

type fakeTimer struct {
	mu      sync.Mutex
	started time.Duration
	kicks   int
}

func (f *fakeTimer) Start(d time.Duration, _ wdt.ResetMode) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = d
}

func (f *fakeTimer) Kick() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kicks++
}

func (f *fakeTimer) Remaining() time.Duration { return 0 }

func (f *fakeTimer) state() (time.Duration, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started, f.kicks
}

func TestRunKicksUntilPaused(t *testing.T) {
	ft := &fakeTimer{}
	w := New(ft)
	w.Interval = time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()

	time.Sleep(20 * time.Millisecond)
	w.Pause()
	time.Sleep(5 * time.Millisecond)
	_, paused := ft.state()
	time.Sleep(20 * time.Millisecond)

	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("Run returned %v", err)
	}

	started, kicks := ft.state()
	if started != DefaultTimeout {
		t.Errorf("timer started with %v", started)
	}
	if paused == 0 || kicks != paused {
		t.Errorf("kicks: %d before and %d after pausing", paused, kicks)
	}
}
