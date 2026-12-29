// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package hostpower

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/core/telemetry/keys"
)

const (
	component = "hostpower"

	// logBurst changes are logged one by one. After that they are counted,
	// and logEvery apart one record tells how many there were: an input that
	// flaps must not push everything else out of the logbook.
	logBurst = 16
	logEvery = 15 * time.Minute
)

func (m *Machine) log(ctx context.Context, level slog.Level, msg string) {
	m.cfg.Log.LogAttrs(ctx, level, msg, slog.String(keys.Component, component))
}

// audit logs what became of a request. Who asked is in the message, as the
// logbook keeps no attributes.
func (m *Machine) audit(ctx context.Context, level slog.Level, msg string, r bmcdev.PowerRequest, from bmcdev.PowerState, attrs ...slog.Attr) {
	who := r.Actor
	if r.Source != who {
		who += ", " + r.Source
	}
	m.cfg.Log.LogAttrs(ctx, level, fmt.Sprintf("%s (%s)", msg, who), append(attrs,
		slog.String(keys.Component, component), slog.String("action", r.Action.String()),
		slog.String("actor", r.Actor), slog.String("source", r.Source),
		slog.String("from", from.String()), slog.String("to", m.Power().String()))...)
}

// changeLog logs the changes that no request of the BMC made, within logBurst
// and logEvery.
type changeLog struct {
	log     *slog.Logger
	paid    time.Time // until when the records written so far use up logEvery
	counted int       // changes since the last record
}

func (l *changeLog) change(ctx context.Context, level slog.Level, from bmcdev.PowerState, to Status) {
	if l.counted > 0 || !l.pay() {
		l.counted++
		return
	}
	l.log.LogAttrs(ctx, level, fmt.Sprintf("host power is %s: %s", to.Power, to.Cause),
		slog.String(keys.Component, component),
		slog.String("from", from.String()), slog.String("to", to.Power.String()))
}

// flush writes how many changes were counted, once a record is due again.
func (l *changeLog) flush(ctx context.Context, is bmcdev.PowerState) {
	if l.counted == 0 || !l.pay() {
		return
	}
	l.log.LogAttrs(ctx, slog.LevelWarn, fmt.Sprintf("host power changed %d more times and is %s", l.counted, is),
		slog.String(keys.Component, component), slog.String("to", is.String()))
	l.counted = 0
}

func (l *changeLog) pay() bool {
	now := time.Now()
	if l.paid.Before(now) {
		l.paid = now
	}
	if l.paid.Sub(now) > (logBurst-1)*logEvery {
		return false
	}
	l.paid = l.paid.Add(logEvery)
	return true
}
