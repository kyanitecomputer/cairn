// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package eeprom

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"

	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/bmccmd"
	"src.kyanite.computer/cairn/pkg/fru"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/telemetry/keys"
)

// Identity is who the unit is, as its EEPROM says: the addresses are in the SKU
// image, the names and numbers in the FRU of the board.
type Identity struct {
	r   io.ReaderAt
	sku sku.Info
	err error // why there is no SKU image
}

var _ interface {
	cairn.Identity
	cairn.Commands
	cairn.Sections
} = (*Identity)(nil)

// New returns the identity in the EEPROM behind r. It reads nothing yet.
func New(r io.ReaderAt) *Identity { return &Identity{r: r} }

// Read implements [cairn.Identity].
func (id *Identity) Read() (cairn.Facts, error) {
	var f cairn.Facts
	if id.sku, id.err = sku.Read(io.NewSectionReader(id.r, 0, sku.MaxImageSize)); id.err != nil {
		id.err = fmt.Errorf("no SKU image: %w", id.err)
	} else {
		f.MAC, f.SharedMAC = id.sku.MAC2(), id.sku.MAC1()
		if id.sku.Dedicated.Valid() {
			f.Unique = hex.EncodeToString(f.MAC[:])
		}
		slog.Info("board identity read", slog.String(keys.Component, "sku"),
			"config", id.sku.ConfigFile, "mac1", net.HardwareAddr(f.SharedMAC[:]), "mac2", net.HardwareAddr(f.MAC[:]))
	}
	b, err := id.board()
	if err != nil {
		err = fmt.Errorf("no board FRU: %w", err)
	}
	f.Manufacturer, f.Model = b.Manufacturer, b.Model
	f.PartNumber, f.SerialNumber, f.AssetTag = b.PartNumber, b.SerialNumber, b.AssetTag
	return f, errors.Join(id.err, err)
}

func (id *Identity) board() (fru.Identity, error) {
	buf := make([]byte, FRUWindow)
	if err := readFull(id.r, buf, int64(FRUOffsets[0])); err != nil {
		return fru.Identity{}, err
	}
	img, err := fru.Parse(buf)
	if err != nil {
		return fru.Identity{}, err
	}
	return img.Identity(), nil
}

// Sections implements [cairn.Sections].
func (id *Identity) Sections() []bmccmd.Section {
	return []bmccmd.Section{{Name: "sku", Help: "board identity", Text: func() string {
		if id.err != nil {
			return id.err.Error()
		}
		mac1, mac2 := id.sku.MAC1(), id.sku.MAC2()
		return fmt.Sprintf("NIC policy:  %s\nMAC1:        %s (%s, NC-SI)\nMAC2:        %s (%s, RGMII)", id.sku.ConfigFile,
			net.HardwareAddr(mac1[:]), id.sku.Shared.Mode, net.HardwareAddr(mac2[:]), id.sku.Dedicated.Mode)
	}}}
}

// Commands implements [cairn.Commands]. The command reports what the EEPROM
// holds, to find out what a unit really has, and leaves serial numbers out.
func (id *Identity) Commands() []console.Command {
	return []console.Command{{
		Name: "eeprom",
		Help: "eeprom — read-only layout of the identity EEPROM: size, SKU image, IPMI FRU areas",
		Run: func([]string) (string, error) {
			var b strings.Builder
			Report(&b, id.r)
			return strings.TrimRight(b.String(), "\n"), nil
		},
	}}
}
