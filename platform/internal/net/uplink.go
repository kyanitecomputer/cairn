// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"context"
	"sync"
)

// LinkSource is a port's link as the address service and the port selection
// see it.
type LinkSource interface {
	// State returns a snapshot of the link.
	State() LinkState
	// Changes returns a channel that receives after changes of the state,
	// coalesced. Only one goroutine receives from it.
	Changes() <-chan struct{}
}

// Selector chooses the port that carries the management address and presents
// its link as one [LinkSource]: UpCount advances whenever the choice changes,
// so the address service asks for a lease again on the new network.
type Selector struct {
	mode  Mode
	ports [2]LinkSource

	mu      sync.Mutex
	active  int
	lastUp  uint64
	gen     uint64
	changed chan struct{}
}

// NewSelector returns the selection for mode over the dedicated and the shared
// port.
func NewSelector(mode Mode, dedicated, shared LinkSource) *Selector {
	s := &Selector{mode: mode, ports: [2]LinkSource{dedicated, shared}, changed: make(chan struct{}, 1)}
	if mode == ModeShared {
		s.active = PortShared
	}
	return s
}

// Mode returns the selection mode.
func (s *Selector) Mode() Mode { return s.mode }

// Active returns the port that carries the management address.
func (s *Selector) Active() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.choose().active
}

// choose recomputes the active port and counts a change of it as a new
// generation. Failover prefers the dedicated port whenever its link is up, and
// keeps the port in use when neither is.
func (s *Selector) choose() *Selector {
	prev := s.active
	switch s.mode {
	case ModeDedicated:
		s.active = PortDedicated
	case ModeShared:
		s.active = PortShared
	case ModeFailover:
		switch {
		case s.ports[PortDedicated].State().Up:
			s.active = PortDedicated
		case s.ports[PortShared].State().Up:
			s.active = PortShared
		}
	}
	if s.active != prev {
		s.gen++
	}
	return s
}

// State returns the link of the active port.
func (s *Selector) State() LinkState {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.choose().ports[s.active].State()
	if st.UpCount != s.lastUp {
		s.gen++
		s.lastUp = st.UpCount
	}
	st.UpCount = s.gen
	return st
}

// Changes returns a channel that receives after a change of the active port
// or of its link.
func (s *Selector) Changes() <-chan struct{} { return s.changed }

// Run forwards the changes of both ports until ctx ends.
func (s *Selector) Run(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.ports[PortDedicated].Changes():
		case <-s.ports[PortShared].Changes():
		}
		s.State()
		select {
		case s.changed <- struct{}{}:
		default:
		}
	}
}
