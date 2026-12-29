// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package busview carries the states of the BMC over its internal NATS bus.
//
// A [Publisher] runs once, next to the owners of the states. It publishes the
// state of the BMC, of the host and the sensors when they change and every ten
// seconds, and passes requests on to the owners. A [View] is what everybody else
// has, such as Redfish and the console: it keeps the last values in memory, so
// reading one never waits for the bus.
//
// The subjects are below kyanite.<domain>.<device>:
//
//	bmc.state, host.state, led.state, sensor.<id>   the states
//	state.get                                       asks for all of them at once
//	host.power, bmc.restart, led.location           requests, answered once accepted
package busview

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/bmcstate"
	"src.kyanite.computer/core/auth"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

// The capabilities of the connections, for the management plane.
const (
	// CapPublish is for the one connection of the [Publisher].
	CapPublish auth.Capability = "state.publish"
	// CapRead lets a [View] read the states.
	CapRead auth.Capability = "state.read"
	// CapPower lets a [View] switch the host.
	CapPower auth.Capability = "host.power"
	// CapRestart lets a [View] restart the BMC.
	CapRestart auth.Capability = "bmc.restart"
	// CapLocation lets a [View] switch the location LED.
	CapLocation auth.Capability = "led.location"
)

const (
	defaultDomain = "local"

	subjectBMC      = "bmc.state"
	subjectHost     = "host.state"
	subjectLED      = "led.state"
	subjectSensor   = "sensor."
	subjectGet      = "state.get"
	subjectPower    = "host.power"
	subjectRestart  = "bmc.restart"
	subjectLocation = "led.location"
)

// ErrConfig reports an unusable configuration.
var ErrConfig = errors.New("busview: invalid config")

// ErrNoLocation refuses to switch a location LED that the board does not have.
var ErrNoLocation = errors.New("this board has no location LED")

// Allow defines the capabilities in a policy. readers are the names of the
// connections that have a [View]: the publisher may answer them, and nobody
// else.
func Allow(pb *auth.PolicyBuilder, readers ...string) {
	const base = "kyanite.{domain}.{device}."
	pub := pb.Capability(CapPublish).
		Publish(base+subjectBMC, base+subjectHost, base+subjectLED, base+subjectSensor+"*").
		Subscribe(base+subjectGet, base+subjectPower, base+subjectRestart, base+subjectLocation)
	for _, r := range readers {
		pub.Publish("_INBOX_" + r + ".>") // the inbox that auth.Plane.ConnectLocal gives
	}
	pb.Capability(CapRead).
		Subscribe(base+subjectBMC, base+subjectHost, base+subjectLED, base+subjectSensor+"*").
		Publish(base + subjectGet)
	pb.Capability(CapPower).Publish(base + subjectPower)
	pb.Capability(CapRestart).Publish(base + subjectRestart)
	pb.Capability(CapLocation).Publish(base + subjectLocation)
}

// prefix returns the start of all subjects.
func prefix(domain, device string) (string, error) {
	for _, token := range []string{domain, device} {
		if token == "" || strings.ContainsAny(token, ".*> \t\r\n") {
			return "", fmt.Errorf("%w: %q cannot be part of a subject", ErrConfig, token)
		}
	}
	return "kyanite." + domain + "." + device + ".", nil
}

var resetTypes = map[bmcdev.PowerAction]v1.ResetType{
	bmcdev.ActionOn:          v1.ResetType_RESET_TYPE_ON,
	bmcdev.ActionGracefulOff: v1.ResetType_RESET_TYPE_GRACEFUL_SHUTDOWN,
	bmcdev.ActionForceOff:    v1.ResetType_RESET_TYPE_FORCE_OFF,
	bmcdev.ActionReset:       v1.ResetType_RESET_TYPE_FORCE_RESTART,
	bmcdev.ActionCycle:       v1.ResetType_RESET_TYPE_POWER_CYCLE,
	bmcdev.ActionNMI:         v1.ResetType_RESET_TYPE_NMI,
	bmcdev.ActionPush:        v1.ResetType_RESET_TYPE_PUSH_POWER_BUTTON,
}

// action returns the action of a reset type, and 0 if there is none.
func action(t v1.ResetType) bmcdev.PowerAction {
	for a, rt := range resetTypes {
		if rt == t {
			return a
		}
	}
	return 0
}

// Actions returns what can be done to the power of the host.
func Actions(h *v1.HostState) []bmcdev.PowerAction {
	var as []bmcdev.PowerAction
	for _, t := range h.GetResetTypes() {
		if a := action(t); a != 0 {
			as = append(as, a)
		}
	}
	return as
}

// refusals are the errors that a caller can tell apart, by their codes in an
// answer.
var refusals = map[string]error{
	"busy":        bmcdev.ErrPowerBusy,
	"state":       bmcdev.ErrPowerState,
	"unsupported": bmcdev.ErrPowerUnsupported,
	"locked":      bmcdev.ErrPanelLocked,
	"no-location": ErrNoLocation,
	"updating":    bmcstate.ErrUpdating,
	"restarting":  bmcstate.ErrRestarting,
}

// refusal is an error that came over the bus.
type refusal struct {
	text string
	is   error
}

func (r *refusal) Error() string { return r.text }

func (r *refusal) Unwrap() error { return r.is }

// Refused reports whether err is the answer to a request, rather than an error
// of the bus, which leaves open what became of it.
func Refused(err error) bool {
	var r *refusal
	return errors.As(err, &r)
}

// refuse returns the answer to a request that failed.
func refuse(err error) *nats.Msg {
	code := "failed"
	for c, is := range refusals {
		if errors.Is(err, is) {
			code = c
		}
	}
	return &nats.Msg{Header: nats.Header{micro.ErrorCodeHeader: {code}, micro.ErrorHeader: {err.Error()}}}
}

// refused returns the error in an answer, if there is one.
func refused(m *nats.Msg) error {
	code := m.Header.Get(micro.ErrorCodeHeader)
	if code == "" {
		return nil
	}
	return &refusal{text: m.Header.Get(micro.ErrorHeader), is: refusals[code]}
}
