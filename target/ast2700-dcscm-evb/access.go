// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package main

import (
	"context"
	"io"
	"log/slog"

	"github.com/usbarmory/tamago/soc/aspeed/ast2700"

	"src.kyanite.computer/cairn/pkg/buildinfo"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishunit"
	"src.kyanite.computer/cairn/pkg/weakkeys"
	"src.kyanite.computer/cairn/target/ast2700-dcscm-evb/board"
	sercon "src.kyanite.computer/cairn/target/ast2700-dcscm-evb/console"
	dcscmnet "src.kyanite.computer/cairn/target/ast2700-dcscm-evb/net"
	"src.kyanite.computer/core/operator"
	"src.kyanite.computer/core/sshd"
	"src.kyanite.computer/core/telemetry/keys"
)

// access is who may manage the board over the network: the accounts, and Redfish
// and SSH, which open no port until an administrator exists.
var access *redfishunit.Unit

// removeWeakKeys deletes the keys that images with the predictable random number
// generator made. It reports whether the stored keys may be used.
func removeWeakKeys() bool {
	n, err := weakkeys.Remove(configStore)
	if err != nil {
		slog.Error("keys of an earlier image cannot be deleted: SSH and Redfish stay off", "err", err)
		return false
	}
	if n > 0 {
		slog.Warn("keys of an earlier image were predictable and are deleted: the board gets new SSH and TLS keys", "count", n)
	}
	return true
}

// initAccess builds the account store, Redfish and the console commands for
// them. Without a network it has the accounts and the commands only.
func initAccess(network bool) {
	ucfg := redfishunit.DefaultConfig()
	ucfg.Cfg, ucfg.Store, ucfg.Kept = cfg, configStore, configKept
	ucfg.Entropy = ast2700.RNGError
	ucfg.Prompt, ucfg.Say = sercon.SecretPrompt, sercon.Say
	if network {
		p := redfishbmc.DefaultConfig()
		p.Identity = redfishbmc.Identity{Manufacturer: "ASPEED", Model: board.Model()}
		p.Firmware = firmware()
		p.Chassis = board2700
		p.Network = netView{}
		p.Log = func(msg string, args ...any) { slog.Info(msg, append(args, slog.String(keys.Component, "redfish"))...) }
		ucfg.Platform = &p
		ucfg.WaitAddress = func(ctx context.Context) bool { return dcscmnet.WaitReady(ctx).IsValid() }
	}
	u, err := redfishunit.New(ucfg)
	if err != nil {
		panic(err) // the configuration is built here; only a code change can break it
	}
	access = u
	if !u.Identity.HasEnabledAdmin() {
		slog.Warn("no administrator: SSH and Redfish are off, create one here with: user add <name> Administrator")
	}
}

// accessServices returns the services of Redfish and SSH.
func accessServices() []operator.Service {
	var svcs []operator.Service
	if access.Eraser != nil {
		svcs = append(svcs, operator.PermanentFunc("eraser", access.Eraser.Run))
	}
	if access.Service != nil {
		svcs = append(svcs, operator.PermanentFunc("redfish", access.Service.Run))
	}
	if err := ast2700.RNGError(); err != nil {
		slog.Error("ssh: no random numbers for keys, SSH stays off", "err", err)
		return svcs
	}
	return append(svcs, operator.PermanentFunc("ssh", runSSH))
}

// runSSH serves the console over SSH to administrators. The host keys are made
// once the network is up, as the first time takes a while.
func runSSH(ctx context.Context) error {
	if !dcscmnet.WaitReady(ctx).IsValid() {
		return ctx.Err()
	}
	srv, err := sshd.New(configStore, access.Identity, func(rw io.ReadWriter) {
		// A shell per session: it carries the line and the history. The
		// account commands are not in it, as they ask for passwords on the
		// serial console.
		sercon.NewShell(consoleOptions()).Run(rw)
	})
	if err != nil {
		return err
	}
	return srv.ListenAndServe(ctx, 22)
}

// firmware reports the sources of the image.
func firmware() redfishbmc.Firmware {
	var fw redfishbmc.Firmware
	for _, c := range buildinfo.Components() {
		rev := buildinfo.Short(c.Revision)
		fw.Components = append(fw.Components, redfishbmc.Component{Name: c.Name, Revision: rev})
		if c.Name == "cairn" {
			fw.Version = rev
		}
	}
	return fw
}

// netView is the management network as the Redfish service sees it.
type netView struct{}

func (netView) Hostname() string { return cfg.Hostname() }

func (netView) Interfaces() []redfishbmc.Interface {
	return []redfishbmc.Interface{dcscmnet.Interface()}
}
