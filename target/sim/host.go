// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build linux

package main

import (
	"sync"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/hostpower"
)

const (
	// hostHold is how long the power button is held to cut the power.
	hostHold = 4 * time.Second
	// hostShutdown is how long the operating system takes to shut down.
	hostShutdown = 2 * time.Second
)

// host is a computer that does what its buttons say, and nothing else.
type host struct {
	mu      sync.Mutex
	on      bool
	pressed time.Time // since when the power button is held, zero if it is not
	offAt   time.Time // when the operating system is done, zero if it runs on
}

func (h *host) Open() (hostpower.Driver, error) { return h, nil }

func (*host) Buttons() []bmcdev.Button {
	return []bmcdev.Button{bmcdev.PowerButton, bmcdev.ResetButton, bmcdev.NMIButton}
}

func (h *host) PowerGood() (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	held := !h.pressed.IsZero() && now.Sub(h.pressed) >= hostHold
	if h.on && (held || !h.offAt.IsZero() && now.After(h.offAt)) {
		h.on, h.offAt = false, time.Time{}
	}
	return h.on, nil
}

func (h *host) Press(b bmcdev.Button) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if b != bmcdev.PowerButton {
		return nil
	}
	h.pressed = time.Now()
	if h.on {
		h.offAt = h.pressed.Add(hostShutdown)
	}
	h.on = true
	return nil
}

func (h *host) Release(bmcdev.Button) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pressed = time.Time{}
	return nil
}
