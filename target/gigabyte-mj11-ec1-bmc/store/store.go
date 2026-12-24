// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package store keeps cairn's persistent data on the boot flash of the
// MJ11-EC1 BMC: a Scree volume on the store area at the top of the chip, and
// the configuration store on it.
//
// The flash is the one fstart boots from, so the package is careful. The
// driver below it may only erase and program the store area; the area is
// checked against the flash map before anything is read; a volume is only
// formatted when the area is blank, as an unmountable one may hold what an
// operator can still recover.
package store

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"src.kyanite.computer/aspeed-go/hal/flash"
	"src.kyanite.computer/aspeed-go/hal/spinor"
	"src.kyanite.computer/cairn/pkg/flashstore"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/flashmap"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/scree"
	"src.kyanite.computer/scree/blkdev"
	"src.kyanite.computer/scree/driver"
)

// defaultWriteUnit is the size of a Scree record: it holds the longest value
// the store takes, with room for a certificate, and is 16 NOR pages.
const defaultWriteUnit = 4096

// Errors returned by the package.
var (
	// ErrMounted reports a request that only makes sense for a store that is
	// not mounted.
	ErrMounted = errors.New("store: the volume is mounted")
	// ErrNotMounted reports a store that has no volume.
	ErrNotMounted = errors.New("store: no volume is mounted")
)

// Config configures a [Store].
type Config struct {
	// Bus is the controller side of the boot flash.
	Bus spinor.Bus
	// ChipSize is the capacity of the flash.
	ChipSize int64
	// Region is the store area. It must lie above everything fstart owns.
	Region flash.Region
	// EraseSize is the erase unit of the volume, [flashmap.EraseSize].
	EraseSize int
	// WriteUnit is the size of a Scree record, 4 KiB.
	WriteUnit int
	// Tick is called after every erase and program, so that a long format
	// can keep the watchdog from resetting the BMC.
	Tick func()
	// Checksum returns the sum of the words of the n bytes at off in the
	// flash, as the controller adds them up. It is optional.
	Checksum func(off int64, n int) (uint32, error)
	// Now is the clock of the boot checks, time.Now if nil.
	Now func() time.Time
	// Sleep is how the flash driver waits for an erase or program to end,
	// time.Sleep if nil. A caller that cannot sleep yet passes a spin.
	Sleep func(time.Duration)
}

// DefaultConfig returns the layout of the board, [flashmap]. Bus has to be
// set.
func DefaultConfig() Config {
	return Config{
		ChipSize:  flashmap.ChipSize,
		Region:    flashmap.Store(),
		EraseSize: flashmap.EraseSize,
		WriteUnit: defaultWriteUnit,
	}
}

// Normalize fills defaults and reports whether the configuration is usable:
// the store area has to be on erase blocks and clear of the firmware.
func (c *Config) Normalize() error {
	if c.ChipSize == 0 {
		c.ChipSize = flashmap.ChipSize
	}
	if c.EraseSize == 0 {
		c.EraseSize = flashmap.EraseSize
	}
	if c.WriteUnit == 0 {
		c.WriteUnit = defaultWriteUnit
	}
	if c.Region.Empty() {
		c.Region = flashmap.Store()
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Bus == nil {
		return errors.New("store: no flash bus")
	}
	areas := []flashmap.Area{
		{Name: "fstart", Region: flash.Region{Base: 0, Size: flashmap.FirmwareSize}},
		{Name: "store", Region: c.Region},
	}
	return flashmap.Check(areas, c.ChipSize, int64(c.EraseSize))
}

// Counters count what the volume asked of the flash since boot.
type Counters struct {
	Reads, Programs, Erases uint64
	ReadBytes, ProgramBytes uint64
	// LastEraseBlock is the offset in the area of the latest erase.
	LastEraseBlock int64
}

// Store is the flash volume and the configuration on it.
type Store struct {
	cfg Config
	nor *spinor.NOR
	win *window
	dev blkdev.BlockDevice

	mu        sync.Mutex
	kv        *cfgstore.Store
	formatted bool
	mountTook time.Duration
	boot      BootSum
}

// Attach identifies the chip and checks it against the layout. It reads
// the chip's registers and writes nothing. Mount makes the volume usable.
func Attach(cfg Config) (*Store, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	ncfg := spinor.DefaultConfig()
	ncfg.Bus = cfg.Bus
	ncfg.Size = cfg.ChipSize
	ncfg.EraseSize = cfg.EraseSize
	ncfg.Writable = cfg.Region
	ncfg.Sleep = cfg.Sleep
	nor, err := spinor.New(ncfg)
	if err != nil {
		return nil, fmt.Errorf("store: flash: %w", err)
	}
	win := &window{
		nor:      nor,
		base:     cfg.Region.Base,
		size:     cfg.Region.Size,
		pageSize: cfg.WriteUnit,
		tick:     cfg.Tick,
		busy:     make(chan struct{}, 1),
	}
	dev, err := blkdev.NewNOR(win)
	if err != nil {
		return nil, fmt.Errorf("store: geometry: %w", err)
	}
	return &Store{cfg: cfg, nor: nor, win: win, dev: flashstore.RetryReads(dev)}, nil
}

// Mount mounts the volume, formatting the area if it is blank, and opens the
// configuration store on it. A volume that does not mount is left as it is.
func (s *Store) Mount() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kv != nil {
		return ErrMounted
	}
	start := s.cfg.Now()
	formatted, err := flashstore.MountOrFormatBlank("config", s.dev, s.nor, "store format")
	if err != nil {
		return err
	}
	kv, err := cfgstore.Open(s.dev)
	if err != nil {
		return fmt.Errorf("store: open the configuration: %w", err)
	}
	s.kv, s.formatted, s.mountTook = kv, formatted, s.cfg.Now().Sub(start)
	return nil
}

// KV returns the configuration store, nil until Mount succeeds.
func (s *Store) KV() *cfgstore.Store {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kv
}

// Format erases and formats the area, which destroys what it holds. It
// refuses a volume that this boot mounted, which is in use; the volume is
// mounted at the next boot.
func (s *Store) Format() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kv != nil {
		return ErrMounted
	}
	return flashstore.Format(s.dev)
}

// quiesceTimeout is longer than the chip takes for an erase, 1 s at most, and
// short enough not to run into the watchdog.
const quiesceTimeout = 2 * time.Second

// Quiesce waits for the erase or write that is under way and keeps all later
// ones from starting, for good: the BMC is about to be reset, and boots from
// this chip, which does not answer reads while it erases. It gives up after 2 s
// and reports whether the chip is idle.
func (s *Store) Quiesce() bool {
	select {
	case s.win.busy <- struct{}{}:
		return true
	case <-time.After(quiesceTimeout):
		return false
	}
}

// Status describes the store for the console.
type Status struct {
	Region flash.Region
	// Chip is what the driver identified.
	Chip spinor.Info
	// StatusRegister is the status register of the chip, and Protected
	// tells that its block protection bits are set, which makes a chip
	// ignore writes in part of its array.
	StatusRegister byte
	Protected      bool
	EraseSize      int
	WriteUnit      int
	// Mounted tells whether the volume is mounted, Formatted that this boot
	// formatted it.
	Mounted, Formatted bool
	// MountTook is how long Mount took, with the format if there was one.
	MountTook time.Duration
	// Volume has the usage of the volume, valid when Mounted.
	Volume scree.StoreStats
	IO     Counters
	Boot   BootSum
}

// Status returns the state of the store.
func (s *Store) Status() Status {
	s.mu.Lock()
	kv, formatted, took, boot := s.kv, s.formatted, s.mountTook, s.boot
	s.mu.Unlock()
	st := Status{
		Region:    s.cfg.Region,
		Chip:      s.nor.Info(),
		EraseSize: s.cfg.EraseSize,
		WriteUnit: s.cfg.WriteUnit,
		Mounted:   kv != nil,
		Formatted: formatted,
		MountTook: took,
		IO:        s.win.counters(),
		Boot:      boot,
	}
	if reg, err := s.nor.Status(); err == nil {
		st.StatusRegister, st.Protected = reg, spinor.BlockProtected(reg)
	}
	if kv != nil {
		st.Volume = kv.Stats()
	}
	return st
}

// bootChunk is how much of the boot area one DMA adds up. The controller is
// busy for as long as it runs, and so are the commands that wait for it, so a
// DMA that never ends costs a chunk's timeout, not the whole area's.
const bootChunk = 1 << 20

// BootSum is what the checks of the boot area found.
type BootSum struct {
	// Sum is the word sum of the first [flashmap.FirmwareSize] bytes of the
	// flash, as of the first check since boot.
	Sum uint32
	// Checks counts the checks that finished, Changed those whose sum
	// differed from the first one.
	Checks, Changed int
	// At is when the last check finished, and Err what stopped the last
	// one, if it did.
	At  time.Time
	Err error
}

// CheckBoot adds up the area that fstart owns, with the controller's DMA, and
// compares the sum with the one from the first check since boot. A boot area
// that nobody wrote has the same sum every time: a different one means that
// something wrote there. It returns the sum, and whether it differs.
func (s *Store) CheckBoot() (sum uint32, changed bool, err error) {
	if s.cfg.Checksum == nil {
		return 0, false, errors.New("store: the controller does not add up the flash")
	}
	for off := int64(0); off < flashmap.FirmwareSize; off += bootChunk {
		part, err := s.cfg.Checksum(off, bootChunk)
		if err != nil {
			s.mu.Lock()
			s.boot.Err = err
			s.mu.Unlock()
			return 0, false, fmt.Errorf("store: boot area at %#x: %w", off, err)
		}
		sum += part
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.boot.Checks == 0 {
		s.boot.Sum = sum
	}
	changed = sum != s.boot.Sum
	s.boot.Checks++
	if changed {
		s.boot.Changed++
	}
	s.boot.At, s.boot.Err = s.cfg.Now(), nil
	return sum, changed, nil
}

// window is the store area seen as a NOR flash of its own, which is what Scree
// is given. It counts what goes through it, and calls Tick after the commands
// that take long.
type window struct {
	nor      *spinor.NOR
	base     int64
	size     int64
	pageSize int
	tick     func()
	// busy holds a token during an erase or a write.
	busy chan struct{}

	reads, programs, erases atomic.Uint64
	readBytes, programBytes atomic.Uint64
	lastErase               atomic.Int64
}

var _ driver.NORFlash = (*window)(nil)

func (w *window) Geometry() driver.Geometry {
	g := w.nor.Geometry()
	return driver.Geometry{
		TotalSize:      w.size,
		EraseBlockSize: g.EraseBlockSize,
		PageSize:       w.pageSize,
		EraseValue:     g.EraseValue,
	}
}

func (w *window) inside(addr int64, n int) bool {
	return addr >= 0 && n >= 0 && addr+int64(n) <= w.size
}

func (w *window) ReadAt(dst []byte, addr int64) (int, error) {
	if !w.inside(addr, len(dst)) {
		return 0, spinor.ErrOutOfRange
	}
	w.reads.Add(1)
	w.readBytes.Add(uint64(len(dst)))
	return w.nor.ReadAt(dst, w.base+addr)
}

func (w *window) WriteAt(src []byte, addr int64) (int, error) {
	if !w.inside(addr, len(src)) {
		return 0, spinor.ErrOutOfRange
	}
	w.programs.Add(1)
	w.programBytes.Add(uint64(len(src)))
	defer w.ticked()
	defer w.acquire()()
	return w.nor.WriteAt(src, w.base+addr)
}

func (w *window) EraseBlock(addr int64) error {
	if !w.inside(addr, 1) {
		return spinor.ErrOutOfRange
	}
	w.erases.Add(1)
	w.lastErase.Store(addr)
	defer w.ticked()
	defer w.acquire()()
	return w.nor.EraseBlock(w.base + addr)
}

// acquire takes the token of busy and returns what gives it back, to defer, as
// a service that panicked in the driver starts again.
func (w *window) acquire() (release func()) {
	w.busy <- struct{}{}
	return func() { <-w.busy }
}

func (w *window) ticked() {
	if w.tick != nil {
		w.tick()
	}
}

func (w *window) counters() Counters {
	return Counters{
		Reads:          w.reads.Load(),
		Programs:       w.programs.Load(),
		Erases:         w.erases.Load(),
		ReadBytes:      w.readBytes.Load(),
		ProgramBytes:   w.programBytes.Load(),
		LastEraseBlock: w.lastErase.Load(),
	}
}
