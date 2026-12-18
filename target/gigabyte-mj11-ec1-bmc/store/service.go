// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package store

import (
	"context"
	"log/slog"
	"time"

	"src.kyanite.computer/core/service"
)

// ServiceConfig configures the store service.
type ServiceConfig struct {
	// Delay is how long after the start the first check of the boot area
	// waits, so that the boot is not competing with it for the controller.
	Delay time.Duration
	// Interval is how often the boot area is checked after that.
	Interval time.Duration
}

// DefaultServiceConfig checks five seconds after the start, and then every
// hour.
func DefaultServiceConfig() ServiceConfig {
	return ServiceConfig{Delay: 5 * time.Second, Interval: time.Hour}
}

// Normalize fills the defaults.
func (c *ServiceConfig) Normalize() {
	def := DefaultServiceConfig()
	if c.Delay <= 0 {
		c.Delay = def.Delay
	}
	if c.Interval <= 0 {
		c.Interval = def.Interval
	}
}

// Service returns the supervised service of the store. It checks that the
// boot area is the one the first check saw, which is what a flash that a
// store shares with the firmware has to show over days of running, and logs an
// error if it changed. It only reads.
func (s *Store) Service(cfg ServiceConfig) service.Service {
	cfg.Normalize()
	return service.New("store", func(ctx context.Context) error {
		wait := cfg.Delay
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(wait):
			}
			wait = cfg.Interval
			sum, changed, err := s.CheckBoot()
			switch {
			case err != nil:
				slog.Warn("store: the boot area could not be added up", "err", err)
			case changed:
				slog.Error("store: THE BOOT AREA CHANGED since the first check of this boot", "sum", sum)
			default:
				slog.Info("store: boot area unchanged", "sum", sum)
			}
		}
	})
}
