// Package store provides the flash-backed Scree volumes for the AST2700 DC-SCM
// board on the FMC-attached SPI NOR:
//
//   - Open carves the JetStream backing store from the top of the chip.
//   - OpenConfig carves a smaller, persistent config/TLS volume just below it.
//
// Both volumes share a single SPI controller and one spinor.NOR (whose mutex
// serializes bus access), so they can live on disjoint regions of the same chip
// without corrupting each other. core/natscore owns the JetStream store-type
// registration; core/cfgstore owns the config KV binding.
//
// This package is only compiled for GOOS=tamago.

//go:build tamago

package store

import (
	"fmt"
	"log/slog"
	"sync"

	"src.kyanite.computer/aspeed-go/hal/spi"
	"src.kyanite.computer/aspeed-go/hal/spinor"
	"src.kyanite.computer/cairn/pkg/flashstore"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/scree/blkdev"
	screedriver "src.kyanite.computer/scree/driver"
)

// DefaultNORSize is the SPI NOR size on the AST2700 DC-SCM board (64 MB).
const DefaultNORSize = 64 << 20

// RegionSize is the size of the dedicated JetStream Scree volume carved from the
// top of the FMC NOR. It is kept small and fixed for two reasons:
//
//   - The store lives on the SAME chip the firmware boots from. It MUST NOT
//     overlap the boot image (which occupies the low part of the NOR), so the
//     volume is placed in a dedicated region at the top of the device.
//   - Formatting erases every journal block one 4 KB sector at a time. On the
//     full 64 MB chip that is ~16k sequential erases (minutes). A 4 MB region
//     is ~1k erases, and it matches the management-plane RAM store budget.
const RegionSize = 4 << 20

// ConfigRegionSize is the persistent config/TLS volume, carved just below the
// JetStream region. Small: it holds a handful of config keys plus the web TLS
// certificate/key.
const ConfigRegionSize = 2 << 20

// configPageSize is the config volume's logical write unit (Scree journal
// record size). Scree stores each metadata record in one write unit
// (journal.append rejects anything larger), so this must comfortably exceed a
// PEM-encoded TLS certificate — a self-signed ECDSA cert is ~650 bytes, well
// over the 512-byte default. 4 KB (one erase block) leaves ample headroom for
// operator-uploaded certificates too. The physical NOR still programs 256-byte
// pages; spinor.WriteAt splits the larger logical writes internally.
const configPageSize = 4096

// A single controller + NOR shared by every volume on the chip. spinor.NOR's
// mutex makes concurrent access from the JetStream and config volumes safe.
var (
	busOnce sync.Once
	busNOR  *spinor.NOR
	busErr  error
)

func openBus(size int64) (*spinor.NOR, error) {
	busOnce.Do(func() {
		ctl := &spi.Controller{Base: spi.AST2700FMCBase, WindowBase: spi.AST2700FMCWindow, MaxCS: 3, SoC: spi.AST2700}
		if err := ctl.Init(); err != nil {
			busErr = fmt.Errorf("init FMC: %w", err)
			return
		}
		bus, err := ctl.Device(0)
		if err != nil {
			busErr = fmt.Errorf("open FMC CE0: %w", err)
			return
		}
		nor := &spinor.NOR{Bus: bus, Size: size, PageSize: 256, EraseSize: 4096}
		if err := nor.Init(); err != nil {
			busErr = fmt.Errorf("init SPI NOR: %w", err)
			return
		}
		id := nor.ReadID()
		slog.Info("store: FMC SPI NOR detected",
			"jedec_id", fmt.Sprintf("%02x %02x %02x", id[0], id[1], id[2]),
			"size", size)
		busNOR = nor
	})
	return busNOR, busErr
}

// mounted records the volumes this boot mounted. Format refuses those: they
// are in use.
var mounted sync.Map

// device returns the block device of a volume on the NOR of size bytes.
func device(v Volume, size int64) (blkdev.BlockDevice, error) {
	nor, err := openBus(size)
	if err != nil {
		return nil, err
	}
	var region screeNOR
	switch v {
	case JetStream:
		// Top of the NOR, above the boot image: a store that reached the
		// firmware region would leave a cold reboot unable to load the payload.
		regionSize := min(int64(RegionSize), size)
		region = screeNOR{nor: nor, base: size - regionSize, size: regionSize}
	case Config:
		base := size - int64(RegionSize) - int64(ConfigRegionSize)
		if base < 0 {
			return nil, fmt.Errorf("store: config region does not fit in %d-byte NOR", size)
		}
		region = screeNOR{nor: nor, base: base, size: ConfigRegionSize, pageSize: configPageSize}
	default:
		return nil, fmt.Errorf("store: unknown volume %q", v)
	}
	dev, err := blkdev.NewNOR(region)
	if err != nil {
		return nil, err
	}
	return flashstore.RetryReads(dev), nil
}

// mountOrFormatBlank checks that dev holds a Scree volume, which it formats if
// the flash is blank. Any other mount failure leaves the device as it is.
func mountOrFormatBlank(v Volume, dev blkdev.BlockDevice) error {
	_, err := flashstore.MountOrFormatBlank(string(v), dev, busNOR, "storefmt "+string(v))
	return err
}

// Open initialises the FMC SPI NOR and returns a Scree block device backed by
// the JetStream region at the top of the chip. size is the NOR capacity in
// bytes (use DefaultNORSize for the DC-SCM board).
//
// The volume is mounted if a valid one is already present, and formatted only
// if the flash is blank. A volume that fails to mount for any other reason is
// left as it is and Open returns an error: its content may be recoverable, and
// Format reformats it on the operator's request.
func Open(size int64) (blkdev.BlockDevice, error) {
	dev, err := device(JetStream, size)
	if err != nil {
		return nil, err
	}
	if err := mountOrFormatBlank(JetStream, dev); err != nil {
		return nil, err
	}
	mounted.Store(JetStream, true)
	return dev, nil
}

// OpenConfig initialises the persistent config/TLS Scree volume on a dedicated
// region just below the JetStream region, and returns a cfgstore.Store bound to
// its "config" namespace. It survives reboots, so the web TLS certificate and
// system configuration persist. size is the NOR capacity in bytes. Like Open,
// it formats blank flash only.
func OpenConfig(size int64) (*cfgstore.Store, error) {
	dev, err := device(Config, size)
	if err != nil {
		return nil, err
	}
	if err := mountOrFormatBlank(Config, dev); err != nil {
		return nil, err
	}
	st, err := cfgstore.Open(dev)
	if err != nil {
		return nil, fmt.Errorf("open config Scree: %w", err)
	}
	mounted.Store(Config, true)
	slog.Info("store: config volume ready (persistent TLS/config on FMC SPI NOR)", "region_size", ConfigRegionSize)
	return st, nil
}

// Format erases and formats a volume on the NOR of size bytes, which destroys
// what it holds. It refuses a volume that this boot mounted, which is in use.
// The volume is mounted at the next boot.
func Format(v Volume, size int64) error {
	if _, ok := mounted.Load(v); ok {
		return fmt.Errorf("store: volume %s is mounted", v)
	}
	dev, err := device(v, size)
	if err != nil {
		return err
	}
	return flashstore.Format(dev)
}

// screeNOR adapts the aspeed-go spinor.NOR to Scree's driver.NORFlash and
// confines the device to a [base, base+size) window of the underlying chip, so
// each Scree volume occupies a dedicated NOR region that never overlaps another
// or the firmware image.
type screeNOR struct {
	nor  *spinor.NOR
	base int64
	size int64
	// pageSize overrides the logical write-unit (Scree record size) for this
	// volume; 0 uses the chip's physical page size.
	pageSize int
}

func (n screeNOR) Geometry() screedriver.Geometry {
	g := n.nor.Geometry()
	page := g.PageSize
	if n.pageSize != 0 {
		page = n.pageSize
	}
	return screedriver.Geometry{
		TotalSize:      n.size,
		EraseBlockSize: g.EraseBlockSize,
		PageSize:       page,
		EraseValue:     g.EraseValue,
	}
}

func (n screeNOR) ReadAt(dst []byte, addr int64) (int, error) {
	return n.nor.ReadAt(dst, n.base+addr)
}

func (n screeNOR) WriteAt(src []byte, addr int64) (int, error) {
	return n.nor.WriteAt(src, n.base+addr)
}

func (n screeNOR) EraseBlock(addr int64) error {
	return n.nor.EraseBlock(n.base + addr)
}
