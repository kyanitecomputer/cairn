// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package cairn

import (
	"context"
	"io"

	"src.kyanite.computer/cairn/pkg/bmccmd"
	"src.kyanite.computer/cairn/pkg/consolebus"
	"src.kyanite.computer/cairn/pkg/hostconsole"
	"src.kyanite.computer/cairn/pkg/hostssh"
	"src.kyanite.computer/core/operator"
	"src.kyanite.computer/core/sshd"
)

// shortLog is how much of the host the serial console shows, which is slow.
const shortLog = 16 << 10

// hostTTY is the serial console of the host: who owns it, and who shows it.
type hostTTY struct {
	owner  *hostconsole.Console
	server *consolebus.Server
	client *consolebus.Client
}

// startHostConsole opens the serial console of the host. Nobody could see it
// without a bus.
func (b *BMC) startHostConsole() error {
	if b.cfg.Host.Console == nil {
		return nil
	}
	owner, err := hostconsole.New(hostconsole.Config{Open: b.cfg.Host.Console.Open})
	if err != nil || b.plane == nil {
		return err
	}
	conn, err := b.plane.ConnectLocal("hostconsole", consolebus.CapServe)
	if err != nil {
		return err
	}
	server, err := consolebus.NewServer(consolebus.ServerConfig{Conn: conn, Domain: busDomain, Device: b.cfg.Board.ID, Owner: owner})
	if err != nil {
		return err
	}
	if conn, err = b.plane.ConnectLocal(clientHostSSH, consolebus.CapWatch, consolebus.CapType); err != nil {
		return err
	}
	client, err := consolebus.NewClient(consolebus.ClientConfig{Conn: conn, Domain: busDomain, Device: b.cfg.Board.ID})
	if err != nil {
		return err
	}
	b.hostTTY = &hostTTY{owner, server, client}
	return nil
}

func (h *hostTTY) services() []operator.Service {
	return []operator.Service{operator.PermanentFunc("hostconsole", h.owner.Run), operator.PermanentFunc("hostconsole-bus", h.server.Run)}
}

// log returns the section that shows the last output, all that there is or the
// end of it.
func (h *hostTTY) log(all bool) bmccmd.Section {
	limit := uint32(shortLog)
	if all {
		limit = 0
	}
	return bmccmd.HostLog(func() (consolebus.Chunk, error) { return h.client.Last(context.Background(), limit) })
}

// closeHostConsole gives the input of the host back to the connector on the board
// before the BMC restarts.
func (b *BMC) closeHostConsole(ctx context.Context) error {
	if b.hostTTY == nil {
		return nil
	}
	return b.hostTTY.owner.Close(ctx)
}

// runHostSSH serves the console of the host over SSH, on a port of its own.
func (b *BMC) runHostSSH(ctx context.Context) error {
	return b.serveSSH(ctx, hostSSHPort, func(rw io.ReadWriter) {
		// The terminal was told why it ended.
		_ = hostssh.Run(ctx, b.hostTTY.client, consolebus.Who{Account: sessionUser(rw), Source: "ssh"}, rw)
	})
}

// serveSSH runs a server for administrators. The port opens only once there is
// one. The host keys wait for the network, as making them takes a while.
func (b *BMC) serveSSH(ctx context.Context, port uint16, session sshd.ShellFunc) error {
	if !b.link.WaitReady(ctx).IsValid() {
		return ctx.Err()
	}
	b.sshKeys.Lock()
	srv, err := sshd.New(b.store, b.redfish.Identity, session)
	b.sshKeys.Unlock()
	if err != nil {
		return err
	}
	return srv.ListenAndServe(ctx, port)
}
