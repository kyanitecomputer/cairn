// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package consolebus carries the serial console of the host over the internal
// NATS bus of the BMC.
//
// A [Server] runs once, next to the owner of the console. It publishes what the
// host prints and answers requests. A [Client] is what everybody else has.
//
// The subjects are below kyanite.<domain>.<device>:
//
//	host.console.out                     the output
//	host.console.log                     asks for the last output
//	host.console.attach, .detach, .in    sessions, and what they type
package consolebus

import (
	"errors"
	"time"

	"src.kyanite.computer/cairn/pkg/busmsg"
	"src.kyanite.computer/core/auth"
)

// The capabilities of the connections, for the management plane.
const (
	// CapServe is for the one connection of the [Server].
	CapServe auth.Capability = "host.console.serve"
	// CapWatch lets a [Client] see the output.
	CapWatch auth.Capability = "host.console.watch"
	// CapType lets a [Client] open sessions and type.
	CapType auth.Capability = "host.console.type"
)

const (
	defaultDomain = "local"

	subjectOut    = "host.console.out"
	subjectLog    = "host.console.log"
	subjectAttach = "host.console.attach"
	subjectDetach = "host.console.detach"
	subjectIn     = "host.console.in"
)

// LostText stands for characters that are missing in the output.
const LostText = "[characters lost]"

var (
	// ErrConfig reports an unusable configuration.
	ErrConfig = errors.New("consolebus: invalid config")
	// ErrNoSession reports a session that does not exist, or no longer does.
	ErrNoSession = errors.New("no such session on the console of the host")
	// ErrNotWriter refuses what a session types that only watches.
	ErrNotWriter = errors.New("somebody else types on the console of the host")
	// ErrFull refuses one more session.
	ErrFull = errors.New("too many sessions on the console of the host")
	// ErrClosed refuses sessions while the BMC restarts.
	ErrClosed = errors.New("the console of the host closes, the BMC restarts")
	// ErrTooLong refuses to type too much at once.
	ErrTooLong = errors.New("too much typed at once")
)

// refusals are the errors that a caller can tell apart.
var refusals = busmsg.Codes{
	"no-session": ErrNoSession, "not-writer": ErrNotWriter, "full": ErrFull, "closed": ErrClosed, "too-long": ErrTooLong,
}

// Who is an account and where it came in.
type Who struct{ Account, Source string }

// Session is how a session stands.
type Session struct {
	ID string
	// Writer is who types, nil if nobody does, and Types whether that is this
	// session.
	Writer *Who
	Types  bool
	// Lease is how long the session lasts if it does not attach again.
	Lease time.Duration
}

// Chunk is a piece of the output.
type Chunk struct {
	// Offset is how many bytes of output there were before Data.
	Offset uint64
	// Data is what the host printed, with [LostText] where the BMC was too slow
	// to receive all of it.
	Data []byte
	// Losses is how often that happened since the last chunk.
	Losses int
}

// Allow defines the capabilities in a policy. clients are the names of the
// connections that have a [Client]: the server may answer them, and nobody else.
func Allow(pb *auth.PolicyBuilder, clients ...string) {
	const base = "kyanite.{domain}.{device}."
	serve := pb.Capability(CapServe).
		Publish(base+subjectOut).
		Subscribe(base+subjectLog, base+subjectAttach, base+subjectDetach, base+subjectIn)
	for _, c := range clients {
		serve.Publish("_INBOX_" + c + ".>") // the inbox that auth.Plane.ConnectLocal gives
	}
	pb.Capability(CapWatch).Subscribe(base + subjectOut).Publish(base + subjectLog)
	pb.Capability(CapType).Publish(base+subjectAttach, base+subjectDetach, base+subjectIn)
}
