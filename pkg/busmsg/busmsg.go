// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package busmsg is what the services of the BMC share to talk over its internal
// bus: the start of the subjects, and answers that carry an error.
package busmsg

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
)

// ErrSubject reports a name that cannot be part of a subject.
var ErrSubject = errors.New("no part of a subject")

// Prefix returns the start of all subjects of a device.
func Prefix(domain, device string) (string, error) {
	for _, token := range []string{domain, device} {
		if token == "" || strings.ContainsAny(token, ".*> \t\r\n") {
			return "", fmt.Errorf("%w: %q", ErrSubject, token)
		}
	}
	return "kyanite." + domain + "." + device + ".", nil
}

// Message is a message of the schema.
type Message interface{ MarshalVT() ([]byte, error) }

// Codes are the errors that a caller can tell apart, by their codes in an answer.
type Codes map[string]error

// Reply returns the answer m.
func (c Codes) Reply(m Message) *nats.Msg {
	b, err := m.MarshalVT()
	if err != nil {
		return c.Refuse(err)
	}
	return &nats.Msg{Data: b}
}

// Refuse returns the answer to a request that failed.
func (c Codes) Refuse(err error) *nats.Msg {
	code := "failed"
	for known, is := range c {
		if errors.Is(err, is) {
			code = known
		}
	}
	return &nats.Msg{Header: nats.Header{micro.ErrorCodeHeader: {code}, micro.ErrorHeader: {err.Error()}}}
}

// Check returns the error in an answer, if there is one.
func (c Codes) Check(m *nats.Msg) error {
	code := m.Header.Get(micro.ErrorCodeHeader)
	if code == "" {
		return nil
	}
	return &refusal{text: m.Header.Get(micro.ErrorHeader), is: c[code]}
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
