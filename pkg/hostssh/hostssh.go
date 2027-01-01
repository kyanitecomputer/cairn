// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package hostssh puts the serial console of the host on the terminal of somebody
// who logged in over SSH.
//
// A session starts with the last output. The first one types, the others watch
// and take over in the order in which they ask. There is no key to leave: the SSH
// client ends the session, OpenSSH with ~. at the start of a line.
package hostssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"src.kyanite.computer/cairn/pkg/consolebus"
)

const (
	// history is what a new session sees of the output before it.
	history = 16 << 10
	// queue is how many messages wait for a slow terminal.
	queue = 64
	// detachTime bounds how long the end of a session takes.
	detachTime = 5 * time.Second

	bell = "\a"
)

// Line is the console of the host, a [consolebus.Client].
type Line interface {
	Follow(take func(consolebus.Chunk)) (stop func(), err error)
	Last(ctx context.Context, limit uint32) (consolebus.Chunk, error)
	Attach(ctx context.Context, id string, who consolebus.Who, watches bool) (consolebus.Session, error)
	Detach(ctx context.Context, id string) error
	Type(ctx context.Context, id string, data []byte) error
}

// session is one terminal.
type session struct {
	line Line
	who  consolebus.Who
	tty  io.Writer
	next uint64 // the offset of the output that the terminal shows next

	state consolebus.Session
	told  string // who types, as the terminal was told last
}

// Run shows the console of the host on tty and lets who type, until the terminal
// is gone or ctx ends. It leaves one goroutine behind that reads from tty.
func Run(ctx context.Context, line Line, who consolebus.Who, tty io.ReadWriter) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &session{line: line, who: who, tty: tty}

	// What does not fit is missing in the offsets, and told as lost.
	output := make(chan consolebus.Chunk, queue)
	stop, err := line.Follow(func(c consolebus.Chunk) {
		select {
		case output <- c:
		default:
		}
	})
	if err != nil {
		return s.end(err)
	}
	defer stop()
	last, err := line.Last(ctx, history)
	if err != nil {
		return s.end(err)
	}
	if err := s.start(last); err != nil {
		return err
	}
	if err := s.attach(ctx); err != nil {
		return s.end(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachTime)
		defer cancel()
		_ = line.Detach(ctx, s.state.ID) // otherwise it ends with its lease
	}()

	input := make(chan []byte)
	go read(ctx, tty, input)
	renew := time.NewTimer(s.state.Lease / 3)
	defer renew.Stop()
	for {
		var err error
		select {
		case <-ctx.Done():
			return s.end(ctx.Err())
		case c := <-output:
			if err := s.show(c); err != nil {
				return err
			}
		case b, ok := <-input:
			if !ok {
				return nil
			}
			err = s.typed(ctx, b)
		case <-renew.C:
			err = s.attach(ctx)
			renew.Reset(s.state.Lease / 3)
		}
		if err != nil {
			return s.end(err)
		}
	}
}

// read passes on what is typed, and closes input once the terminal is gone.
func read(ctx context.Context, tty io.Reader, input chan<- []byte) {
	defer close(input)
	for {
		b := make([]byte, 1024)
		n, err := tty.Read(b)
		if n > 0 {
			select {
			case input <- b[:n]:
			case <-ctx.Done():
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// start shows what the host printed before.
func (s *session) start(last consolebus.Chunk) error {
	s.next = last.Offset + uint64(len(last.Data))
	text := last.Data
	if last.Offset > 0 {
		// It starts in the middle of a line, or of a control sequence.
		if _, rest, ok := bytes.Cut(text, []byte("\n")); ok {
			text = rest
		}
	}
	_, err := s.tty.Write(text)
	return err
}

// show shows new output. The start of it may be known from [session.start].
func (s *session) show(c consolebus.Chunk) error {
	end := c.Offset + uint64(len(c.Data))
	if end <= s.next {
		return nil
	}
	if c.Offset > s.next {
		if _, err := io.WriteString(s.tty, consolebus.LostText); err != nil {
			return err
		}
	}
	if c.Offset < s.next {
		c.Data = c.Data[s.next-c.Offset:]
	}
	s.next = end
	_, err := s.tty.Write(c.Data)
	return err
}

// attach opens the session or keeps it open, and tells who types if that changed.
func (s *session) attach(ctx context.Context) error {
	state, err := s.line.Attach(ctx, s.state.ID, s.who, false)
	if errors.Is(err, consolebus.ErrNoSession) {
		// The BMC was too busy to keep it. A new one watches if somebody types.
		state, err = s.line.Attach(ctx, "", s.who, false)
	}
	if err != nil {
		return err
	}
	if state.Lease <= 0 {
		return errors.New("hostssh: a session without an end")
	}
	s.state = state
	text := "nobody types"
	switch {
	case state.Types:
		text = "you type on the console of the host, ~. ends the session"
	case state.Writer != nil:
		text = fmt.Sprintf("%s types on the console of the host (%s), you watch", state.Writer.Account, state.Writer.Source)
	}
	if text == s.told {
		return nil
	}
	s.told = text
	return s.say(text)
}

// typed sends b to the host. What a session types that only watches is dropped,
// also if it may type from then on: nobody should find out by pressing a key.
func (s *session) typed(ctx context.Context, b []byte) error {
	if s.state.Types {
		err := s.line.Type(ctx, s.state.ID, b)
		if !errors.Is(err, consolebus.ErrNoSession) && !errors.Is(err, consolebus.ErrNotWriter) {
			return err
		}
	}
	if err := s.attach(ctx); err != nil {
		return err
	}
	_, err := io.WriteString(s.tty, bell)
	return err
}

// end tells why the session ends.
func (s *session) end(err error) error {
	_ = s.say("the session ends: " + err.Error())
	return err
}

// say shows a line that is not from the host.
func (s *session) say(text string) error {
	_, err := fmt.Fprintf(s.tty, "\r\n[%s]\r\n", text)
	return err
}
