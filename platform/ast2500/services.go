// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2500

import (
	"context"

	soc "github.com/usbarmory/tamago/soc/aspeed/ast2500"

	"src.kyanite.computer/core/operator"
)

// Services implements [cairn.Services].
func (s *SoC) Services() []operator.Service {
	return []operator.Service{operator.PermanentFunc("irq", s.serveInterrupts)}
}

// serveInterrupts handles the interrupts. It does not return.
func (s *SoC) serveInterrupts(context.Context) error {
	s.irqUp.Store(true)
	soc.ARM.ServiceInterrupts(soc.VIC.Service)
	return nil
}
