// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package control

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"
)

const (
	localTick = 100 * time.Millisecond
	// hangTime is how long a round may take until the fans are released
	// without it.
	hangTime = 10 * time.Second
	// releaseTries is how often Run tries to release the fans when it ends.
	releaseTries = 20
)

// Local is the loop on the main core.
type Local struct {
	cfg Config
	e   *engine
}

var _ Loop = (*Local)(nil)

// NewLocal returns a loop that uses hw itself.
func NewLocal(cfg Config, hw Driver) (*Local, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	if hw == nil {
		return nil, fmt.Errorf("%w: no driver", ErrConfig)
	}
	l := &Local{cfg: cfg}
	l.e = newEngine(&l.cfg, hw)
	return l, nil
}

// Run implements [Loop]. The fans are released when it returns.
func (l *Local) Run(ctx context.Context) error {
	l.e.reset()
	if err := l.e.release(Starting); err != nil {
		l.cfg.Log.Error("fan: cannot release the fans", "err", err)
	}
	var ended atomic.Bool
	var timer *time.Timer
	timer = time.AfterFunc(hangTime, func() {
		l.e.tripped.Store(true)
		err := l.e.release(Hardware)
		l.cfg.Log.Error("fan: the control loop hangs, releasing all fans", "err", err)
		if err != nil && !ended.Load() {
			timer.Reset(time.Second)
		}
	})
	defer func() {
		ended.Store(true)
		timer.Stop()
		for range releaseTries {
			if l.e.release(Starting) == nil {
				return
			}
			time.Sleep(localTick)
		}
		l.cfg.Log.Error("fan: cannot release the fans")
	}()
	tick := time.NewTicker(localTick)
	defer tick.Stop()
	for {
		timer.Reset(hangTime)
		l.e.step(time.Now, l.cfg.HostOn())
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// Readings implements [Loop].
func (l *Local) Readings() []Reading { return l.e.readings() }

// Fans implements [Loop].
func (l *Local) Fans() []FanStatus { return l.e.fanStatus() }

// logFan logs that a fan was released or taken over.
func logFan(log *slog.Logger, f FanStatus, input Reading) {
	attrs := []any{"fan", f.Name, "why", f.Reason.String(), "rpm", f.RPM}
	if input.Err == nil {
		attrs = append(attrs, "temperature", fmt.Sprintf("%.1f", float64(input.Value)/1000))
	}
	switch {
	case f.Reason == 0:
		log.Info("fan follows its curve", "fan", f.Name, "rpm", f.RPM)
	case f.Reason.fault():
		log.Warn("fan released", attrs...)
	default:
		log.Info("fan released", attrs...)
	}
}
