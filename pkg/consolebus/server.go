// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package consolebus

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/nats-io/nats.go"

	"src.kyanite.computer/cairn/pkg/busmsg"
	"src.kyanite.computer/core/bus"
	"src.kyanite.computer/core/telemetry/keys"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

const (
	// gather is how long output is collected, so that not every few
	// characters become a message.
	gather = 20 * time.Millisecond
	// maxOutput bounds the output in one message.
	maxOutput = 8 << 10
	// maxInput bounds what is typed at once. Sending it takes 0.2 s.
	maxInput  = 2 << 10
	component = "consolebus"
)

// Owner is the one who has the console of the host.
type Owner interface {
	// Fresh has a value when there is something to Take.
	Fresh() <-chan struct{}
	// Take returns the next output, up to limit bytes, and false if there is
	// none.
	Take(limit int) (Chunk, bool)
	// Last returns the end of the output, up to limit bytes.
	Last(limit int) Chunk
	// Attach opens a session if id is empty, and keeps one open otherwise.
	Attach(id string, who Who, watches bool) (Session, error)
	Detach(id string) error
	// Type sends to the host.
	Type(id string, data []byte) error
}

// ServerConfig configures a [Server].
type ServerConfig struct {
	// Conn needs [CapServe].
	Conn *bus.Conn
	// Domain and Device are the ones of the management plane. The default
	// domain is "local".
	Domain, Device string
	Owner          Owner
	// Log receives the errors. The default is the default logger.
	Log *slog.Logger

	prefix string
}

// Normalize fills defaults and reports whether the configuration is usable.
func (c *ServerConfig) Normalize() error {
	if c.Conn == nil || c.Owner == nil {
		return fmt.Errorf("%w: a connection and an owner are needed", ErrConfig)
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	var err error
	c.prefix, err = prefix(&c.Domain, c.Device)
	return err
}

func prefix(domain *string, device string) (string, error) {
	if *domain == "" {
		*domain = defaultDomain
	}
	p, err := busmsg.Prefix(*domain, device)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrConfig, err)
	}
	return p, nil
}

// Server puts the console of the host on the bus.
type Server struct{ cfg ServerConfig }

// NewServer returns a server for [Server.Run].
func NewServer(cfg ServerConfig) (*Server, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return &Server{cfg}, nil
}

// Run publishes and answers until ctx ends.
func (s *Server) Run(ctx context.Context) error {
	for subject, answer := range map[string]func([]byte) (busmsg.Message, error){
		subjectLog: s.last, subjectAttach: s.attach, subjectDetach: s.detach, subjectIn: s.input,
	} {
		sub, err := s.cfg.Conn.Subscribe(s.cfg.prefix+subject, func(m *nats.Msg) {
			var reply *nats.Msg
			if a, err := answer(m.Data); err != nil {
				reply = refusals.Refuse(err)
			} else {
				reply = refusals.Reply(a)
			}
			if err := m.RespondMsg(reply); err != nil {
				s.log(ctx, fmt.Sprintf("answer %s: %v", subject, err))
			}
		})
		if err != nil {
			return fmt.Errorf("consolebus: subscribe to %s: %w", subject, err)
		}
		defer func() { _ = sub.Unsubscribe() }()
	}
	failed := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.cfg.Owner.Fresh():
		}
		err := s.publish()
		if err != nil && !failed {
			s.log(ctx, fmt.Sprintf("publish: %v", err))
		}
		failed = err != nil
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(gather):
		}
	}
}

// publish sends all output that is there.
func (s *Server) publish() error {
	for {
		c, ok := s.cfg.Owner.Take(maxOutput)
		if !ok {
			return nil
		}
		m := &v1.HostConsoleOutput{Offset: c.Offset, Data: c.Data, Overruns: uint32(c.Losses)}
		b, err := m.MarshalVT()
		if err != nil {
			return err
		}
		if err := s.cfg.Conn.Publish(s.cfg.prefix+subjectOut, b); err != nil {
			return err
		}
	}
}

func (s *Server) last(data []byte) (busmsg.Message, error) {
	var r v1.GetHostConsoleLogRequest
	if err := r.UnmarshalVT(data); err != nil {
		return nil, err
	}
	limit := math.MaxInt32
	if r.GetMaxBytes() != 0 {
		limit = int(min(r.GetMaxBytes(), math.MaxInt32))
	}
	c := s.cfg.Owner.Last(limit)
	return &v1.GetHostConsoleLogResponse{Offset: c.Offset, Data: c.Data}, nil
}

func (s *Server) attach(data []byte) (busmsg.Message, error) {
	var r v1.AttachHostConsoleRequest
	if err := r.UnmarshalVT(data); err != nil {
		return nil, err
	}
	who := Who{r.GetRequester().GetAccount(), r.GetRequester().GetSource()}
	a, err := s.cfg.Owner.Attach(r.GetSessionId(), who, r.GetReadOnly())
	if err != nil {
		return nil, err
	}
	m := &v1.AttachHostConsoleResponse{SessionId: a.ID, IsWriter: a.Types, LeaseSeconds: uint32(a.Lease / time.Second)}
	if a.Writer != nil {
		m.Writer = &v1.Requester{Account: a.Writer.Account, Source: a.Writer.Source}
	}
	return m, nil
}

func (s *Server) detach(data []byte) (busmsg.Message, error) {
	var r v1.DetachHostConsoleRequest
	if err := r.UnmarshalVT(data); err != nil {
		return nil, err
	}
	return &v1.DetachHostConsoleResponse{}, s.cfg.Owner.Detach(r.GetSessionId())
}

func (s *Server) input(data []byte) (busmsg.Message, error) {
	var r v1.HostConsoleInput
	if err := r.UnmarshalVT(data); err != nil {
		return nil, err
	}
	if len(r.GetData()) > maxInput {
		return nil, ErrTooLong
	}
	return &v1.HostConsoleInputResponse{}, s.cfg.Owner.Type(r.GetSessionId(), r.GetData())
}

func (s *Server) log(ctx context.Context, msg string) {
	s.cfg.Log.LogAttrs(ctx, slog.LevelWarn, msg, slog.String(keys.Component, component))
}
