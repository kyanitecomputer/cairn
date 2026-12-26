// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package ast2700

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"src.kyanite.computer/aspeed-go/hal/spi"
	"src.kyanite.computer/aspeed-go/hal/spinor"
	"src.kyanite.computer/cairn"
	"src.kyanite.computer/cairn/pkg/flashstore"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/telemetry/keys"
	"src.kyanite.computer/scree/blkdev"
	"src.kyanite.computer/scree/driver"
)

const (
	flashPage  = 256
	flashErase = 4096
	// storePage is the largest record of the store. An account with its SSH
	// keys and a certificate have to fit.
	storePage = 4096
)

// FlashConfig says where the store is on the boot flash. Everything below Offset
// belongs to the firmware.
type FlashConfig struct {
	// Size is the size of the chip, and Offset and Store where the store
	// begins and how long it is, all in bytes.
	Size, Offset, Store int64
}

// Flash is the store on the boot flash, which is on chip select 0 of the FMC.
type Flash struct {
	cfg FlashConfig
	kv  *cfgstore.Store // nil if it did not open
}

var _ interface {
	cairn.Store
	cairn.Commands
} = (*Flash)(nil)

// Flash returns the store on the boot flash.
func (*SoC) Flash(cfg FlashConfig) *Flash { return &Flash{cfg: cfg} }

// Open implements [cairn.Store]. It formats a blank flash. A store that cannot be
// read stays as it is until somebody formats it.
func (f *Flash) Open() (*cfgstore.Store, error) {
	nor, dev, err := f.device()
	if err != nil {
		return nil, err
	}
	id := nor.ReadID()
	slog.Info("boot flash found", slog.String(keys.Component, "store"),
		"jedec_id", fmt.Sprintf("% x", id[:]), "store_offset", f.cfg.Offset, "store_size", f.cfg.Store)
	if _, err := flashstore.MountOrFormatBlank("config", dev, nor, "store format"); err != nil {
		return nil, err
	}
	kv, err := cfgstore.Open(dev)
	if err != nil {
		return nil, err
	}
	f.kv = kv
	return kv, nil
}

func (f *Flash) device() (*spinor.NOR, blkdev.BlockDevice, error) {
	if c := f.cfg; c.Offset < 0 || c.Store <= 0 || c.Offset+c.Store > c.Size {
		return nil, nil, fmt.Errorf("ast2700: the store at %#x with %#x bytes is not on a flash of %#x", c.Offset, c.Store, c.Size)
	}
	ctl := &spi.Controller{Base: spi.AST2700FMCBase, WindowBase: spi.AST2700FMCWindow, MaxCS: 3, SoC: spi.AST2700}
	if err := ctl.Init(); err != nil {
		return nil, nil, fmt.Errorf("ast2700: flash controller: %w", err)
	}
	bus, err := ctl.Device(0)
	if err != nil {
		return nil, nil, fmt.Errorf("ast2700: flash chip: %w", err)
	}
	nor := &spinor.NOR{Bus: bus, Size: f.cfg.Size, PageSize: flashPage, EraseSize: flashErase}
	if err := nor.Init(); err != nil {
		return nil, nil, fmt.Errorf("ast2700: flash chip: %w", err)
	}
	dev, err := blkdev.NewNOR(region{nor, f.cfg.Offset, f.cfg.Store})
	if err != nil {
		return nil, nil, err
	}
	return nor, flashstore.RetryReads(dev), nil
}

// Commands implements [cairn.Commands].
func (f *Flash) Commands() []console.Command {
	const usage = "usage: store [status|format]"
	return []console.Command{{
		Name: "store",
		Help: "store [status|format] — use of the store and damage found in it; format erases one that could not be opened",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"status", "format"}
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			switch strings.Join(args, " ") {
			case "", "status":
				if f.kv == nil {
					return "the store on the flash is not open, see: show state", nil
				}
				return flashstore.Report(f.kv.Stats()), nil
			case "format":
				return f.format()
			}
			return usage, nil
		},
	}}
}

// format erases the store unless it is in use.
func (f *Flash) format() (string, error) {
	if f.kv != nil {
		return "", errors.New("the store is in use")
	}
	_, dev, err := f.device()
	if err != nil {
		return "", err
	}
	if err := flashstore.Format(dev); err != nil {
		return "", err
	}
	return "formatted, it is used from the next start on", nil
}

// region is the part of the flash that the store may touch.
type region struct {
	nor        *spinor.NOR
	base, size int64
}

func (r region) Geometry() driver.Geometry {
	g := r.nor.Geometry()
	return driver.Geometry{TotalSize: r.size, EraseBlockSize: g.EraseBlockSize, PageSize: storePage, EraseValue: g.EraseValue}
}

func (r region) ReadAt(b []byte, off int64) (int, error)  { return r.nor.ReadAt(b, r.base+off) }
func (r region) WriteAt(b []byte, off int64) (int, error) { return r.nor.WriteAt(b, r.base+off) }
func (r region) EraseBlock(off int64) error               { return r.nor.EraseBlock(r.base + off) }
