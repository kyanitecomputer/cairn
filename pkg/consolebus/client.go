// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package consolebus

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"src.kyanite.computer/cairn/pkg/busmsg"
	"src.kyanite.computer/core/bus"
	"src.kyanite.computer/core/telemetry/keys"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

const askTime = 5 * time.Second

// ClientConfig configures a [Client].
type ClientConfig struct {
	// Conn needs [CapWatch], and [CapType] for the sessions.
	Conn *bus.Conn
	// Domain and Device are the ones of the management plane. The default
	// domain is "local".
	Domain, Device string
	// Log receives the errors. The default is the default logger.
	Log *slog.Logger

	prefix string
}

// Normalize fills defaults and reports whether the configuration is usable.
func (c *ClientConfig) Normalize() error {
	if c.Conn == nil {
		return fmt.Errorf("%w: no connection", ErrConfig)
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	var err error
	c.prefix, err = prefix(&c.Domain, c.Device)
	return err
}

// Client watches the console of the host, and types on it. It is safe for
// concurrent use.
type Client struct{ cfg ClientConfig }

// NewClient returns a client.
func NewClient(cfg ClientConfig) (*Client, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return &Client{cfg}, nil
}

// Follow calls take with the output from now on, until stop is called. take must
// not wait for long.
func (c *Client) Follow(take func(Chunk)) (stop func(), err error) {
	sub, err := c.cfg.Conn.Subscribe(c.cfg.prefix+subjectOut, func(m *nats.Msg) {
		var o v1.HostConsoleOutput
		if err := o.UnmarshalVT(m.Data); err != nil {
			c.cfg.Log.Warn(fmt.Sprintf("bad message on %s: %v", m.Subject, err), slog.String(keys.Component, component))
			return
		}
		take(Chunk{Offset: o.GetOffset(), Data: o.GetData(), Losses: int(o.GetOverruns())})
	})
	if err != nil {
		return nil, fmt.Errorf("consolebus: subscribe to %s: %w", subjectOut, err)
	}
	return func() { _ = sub.Unsubscribe() }, nil
}

// Last returns the end of the output, up to limit bytes. A limit of 0 is all that
// the BMC still has.
func (c *Client) Last(ctx context.Context, limit uint32) (Chunk, error) {
	m, err := c.request(ctx, subjectLog, &v1.GetHostConsoleLogRequest{MaxBytes: limit})
	if err != nil {
		return Chunk{}, err
	}
	var r v1.GetHostConsoleLogResponse
	if err := r.UnmarshalVT(m.Data); err != nil {
		return Chunk{}, err
	}
	return Chunk{Offset: r.GetOffset(), Data: r.GetData()}, nil
}

// Attach opens a session if id is empty, and keeps one open otherwise. One that
// does not only watch types as soon as nobody else does.
func (c *Client) Attach(ctx context.Context, id string, who Who, watches bool) (Session, error) {
	m, err := c.request(ctx, subjectAttach, &v1.AttachHostConsoleRequest{
		SessionId: id, Requester: &v1.Requester{Account: who.Account, Source: who.Source}, ReadOnly: watches,
	})
	if err != nil {
		return Session{}, err
	}
	var r v1.AttachHostConsoleResponse
	if err := r.UnmarshalVT(m.Data); err != nil {
		return Session{}, err
	}
	s := Session{ID: r.GetSessionId(), Types: r.GetIsWriter(), Lease: time.Duration(r.GetLeaseSeconds()) * time.Second}
	if w := r.GetWriter(); w != nil {
		s.Writer = &Who{w.GetAccount(), w.GetSource()}
	}
	return s, nil
}

// Detach ends a session.
func (c *Client) Detach(ctx context.Context, id string) error {
	_, err := c.request(ctx, subjectDetach, &v1.DetachHostConsoleRequest{SessionId: id})
	return err
}

// Type sends data to the host. It returns once the host got it.
func (c *Client) Type(ctx context.Context, id string, data []byte) error {
	for len(data) > 0 {
		n := min(len(data), maxInput)
		if _, err := c.request(ctx, subjectIn, &v1.HostConsoleInput{SessionId: id, Data: data[:n]}); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

func (c *Client) request(ctx context.Context, subject string, m busmsg.Message) (*nats.Msg, error) {
	b, err := m.MarshalVT()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	answer, err := c.cfg.Conn.Request(ctx, c.cfg.prefix+subject, b)
	if err != nil {
		return nil, fmt.Errorf("consolebus: %s: %w", subject, err)
	}
	return answer, refusals.Check(answer)
}
