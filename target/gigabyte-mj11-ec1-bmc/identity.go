// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package main

import (
	"io"
	"log/slog"

	board "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/board"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku"

	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/core/telemetry/keys"
)

// loadIdentity reads the SKU image at the start of the identity EEPROM and logs
// what it found. It never blocks the boot: without a usable EEPROM the MACs
// are fallback. It also returns the whole EEPROM, nil if it did not open, for
// the console to inspect.
func loadIdentity(fallback [6]byte) (sku.Identity, io.ReaderAt) {
	eeprom, err := board.EEPROM()
	var r io.ReaderAt
	if eeprom != nil {
		r = io.NewSectionReader(eeprom, 0, sku.MaxImageSize)
	}
	id := sku.Load(r, err, fallback)
	if id.Err != nil {
		slog.Warn("board identity EEPROM unusable, using the fallback MAC",
			slog.String(keys.Component, "sku"),
			slog.String("err", id.Err.Error()),
			slog.String("mac", sku.FormatMAC(id.Mgmt)))
		return id, eeprom
	}
	slog.Info("board identity read",
		slog.String(keys.Component, "sku"),
		slog.String("config", id.Info.ConfigFile),
		slog.String("mac1", sku.FormatMAC(id.MAC1)),
		slog.String("mac2", sku.FormatMAC(id.MAC2)),
		slog.String("mgmt", sku.FormatMAC(id.Mgmt)),
		slog.String("source", string(id.MgmtSource)))
	if id.MgmtSource == sku.FromFallback {
		slog.Warn("no dedicated MAC in the SKU, using the fallback",
			slog.String(keys.Component, "sku"), slog.String("mac", sku.FormatMAC(id.Mgmt)))
	}
	return id, eeprom
}

// logMgmtMAC says which address the management port ends up with: an
// operator's configured one wins over the EEPROM's, which wins over the
// fallback.
func logMgmtMAC(cfg *config.Manager, id sku.Identity) {
	mac, src := cfg.MgmtMAC(), string(id.MgmtSource)
	if mac != id.Mgmt {
		src = "config override"
	}
	slog.Info("management MAC",
		slog.String(keys.Component, "sku"),
		slog.String("mac", sku.FormatMAC(mac)),
		slog.String("source", src))
}
