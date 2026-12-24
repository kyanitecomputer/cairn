// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package store

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/aspeed-go/hal/flash"
	"src.kyanite.computer/aspeed-go/hal/spinor"
	"src.kyanite.computer/aspeed-go/hal/spinor/spinortest"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/flashmap"
	"src.kyanite.computer/core/cfgstore"
)

// A 32 MiB chip keeps the tests light; the store sits at its top, above the
// 16 MiB the firmware owns, as it does on the 64 MiB chip.
const (
	testChip   = 32 << 20
	testRegion = 2 << 20
)

func chipConfig() spinortest.Config {
	c := spinortest.MicronMT25QL512()
	c.ID = [3]byte{0x20, 0xba, 0x19}
	return c
}

// firmware fills the first 16 MiB the way an image would: not erased, and
// not the same everywhere.
func firmware(chip *spinortest.Chip) {
	data := chip.Data()[:flashmap.FirmwareSize]
	for i := range 4096 {
		data[i] = byte(i*31 + i>>8)
	}
	for n := 4096; n < len(data); n *= 2 {
		copy(data[n:], data[:n])
	}
}

func testConfig(bus spinor.Bus) Config {
	cfg := DefaultConfig()
	cfg.Bus = bus
	cfg.ChipSize = testChip
	cfg.Region = flash.Region{Base: testChip - testRegion, Size: testRegion}
	return cfg
}

func newChip() *spinortest.Chip {
	chip := spinortest.Erased(chipConfig(), testChip)
	firmware(chip)
	return chip
}

func mounted(t *testing.T, chip *spinortest.Chip) *Store {
	t.Helper()
	s, err := Attach(testConfig(chip))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if err := s.Mount(); err != nil {
		t.Fatalf("Mount: %v", err)
	}
	return s
}

func TestBlankFlashIsFormattedAndRemounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chip := newChip()
		boot := bytes.Clone(chip.Data()[:flashmap.FirmwareSize])
		s := mounted(t, chip)
		if st := s.Status(); !st.Mounted || !st.Formatted {
			t.Fatalf("Status = %+v", st)
		}
		m := config.New(s.KV(), config.Defaults{Hostname: "mj11", MgmtIP: netip.MustParsePrefix("192.168.0.2/24"), MgmtMAC: [6]byte{2, 0, 0, 0, 0, 1}})
		ed := m.NewEditor()
		if err := ed.Set("hostname", "persisted"); err != nil {
			t.Fatal(err)
		}
		if err := ed.Set("mgmt_ip", "10.9.8.7/24"); err != nil {
			t.Fatal(err)
		}
		if _, err := ed.Save(); err != nil {
			t.Fatal(err)
		}

		// A warm reboot: a new driver on the same chip.
		again := mounted(t, chip)
		if again.Status().Formatted {
			t.Error("the second boot formatted the volume")
		}
		m2 := config.New(again.KV(), config.Defaults{Hostname: "mj11", MgmtIP: netip.MustParsePrefix("192.168.0.2/24")})
		if m2.Hostname() != "persisted" || m2.MgmtIP().String() != "10.9.8.7/24" {
			t.Errorf("after the reboot: %s", m2.SystemSummary())
		}

		if !bytes.Equal(boot, chip.Data()[:flashmap.FirmwareSize]) {
			t.Error("the firmware area changed")
		}
		for _, op := range chip.Ops() {
			if op.Addr < testChip-testRegion {
				t.Errorf("op outside the store: %+v", op)
			}
		}
		if v := chip.Violations(); len(v) != 0 {
			t.Errorf("chip violations: %v", v)
		}
	})
}

func TestVolumeThatDoesNotMountIsLeftAlone(t *testing.T) {
	tests := []struct {
		name string
		fill func(region []byte)
	}{
		{"foreign data", func(r []byte) { copy(r, bytes.Repeat([]byte("not scree "), 100)) }},
		{"torn superblock", func(r []byte) { copy(r, "SCREE\x00\x01\x00junk") }},
		{"all zeros", func(r []byte) { clear(r) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				chip := newChip()
				tt.fill(chip.Data()[testChip-testRegion:])
				before := bytes.Clone(chip.Data())
				s, err := Attach(testConfig(chip))
				if err != nil {
					t.Fatal(err)
				}
				if err := s.Mount(); err == nil {
					t.Fatal("Mount succeeded")
				}
				if s.KV() != nil {
					t.Error("a store came out of a failed mount")
				}
				if len(chip.Ops()) != 0 || !bytes.Equal(before, chip.Data()) {
					t.Errorf("the chip was written: %v", chip.Ops())
				}
				if st := s.Status(); st.Mounted || !st.Region.Contains(st.Region.Base, 1) {
					t.Errorf("Status = %+v", st)
				}
			})
		})
	}
}

func TestFormatOnlyWhenNotMounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chip := newChip()
		clear(chip.Data()[testChip-testRegion:][:64])
		s, err := Attach(testConfig(chip))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Mount(); err == nil {
			t.Fatal("Mount succeeded")
		}
		if err := s.Format(); err != nil {
			t.Fatalf("Format: %v", err)
		}
		fresh := mounted(t, chip)
		if err := fresh.Format(); !errors.Is(err, ErrMounted) {
			t.Errorf("Format of a mounted volume: %v", err)
		}
		if err := fresh.Mount(); !errors.Is(err, ErrMounted) {
			t.Errorf("second Mount: %v", err)
		}
	})
}

// recorder counts the commands that reach the chip.
type recorder struct {
	spinor.Bus
	commands int
}

func (r *recorder) Command(tx, rx []byte) error {
	r.commands++
	return r.Bus.Command(tx, rx)
}

func TestRegionOverlappingTheFirmwareIsRefusedBeforeTheChipIsTouched(t *testing.T) {
	tests := []struct {
		name   string
		region flash.Region
		want   error
	}{
		{"in the firmware", flash.Region{Base: flashmap.FirmwareSize - flashmap.EraseSize, Size: 4 * flashmap.EraseSize}, flashmap.ErrFirmware},
		{"at the start", flash.Region{Base: 0, Size: 2 << 20}, flashmap.ErrFirmware},
		{"off the erase blocks", flash.Region{Base: testChip - testRegion + 4096, Size: testRegion - 4096}, flashmap.ErrLayout},
		{"past the chip", flash.Region{Base: testChip - 1<<20, Size: 2 << 20}, flashmap.ErrLayout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &recorder{Bus: newChip()}
			cfg := testConfig(rec)
			cfg.Region = tt.region
			if _, err := Attach(cfg); !errors.Is(err, tt.want) {
				t.Errorf("Attach error = %v, want %v", err, tt.want)
			}
			if rec.commands != 0 {
				t.Errorf("%d commands reached the chip", rec.commands)
			}
		})
	}
}

func TestChipTooSmallForTheBoardIsRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := testConfig(newChip())
		cfg.ChipSize = 64 << 20
		cfg.Region = flashmap.Store()
		if _, err := Attach(cfg); !errors.Is(err, spinor.ErrGeometry) {
			t.Errorf("Attach error = %v, want ErrGeometry", err)
		}
	})
}

func TestStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chip := newChip()
		chip.Protect(testChip-8<<20, testChip-4<<20)
		s := mounted(t, chip)
		before := s.Status()
		if before.Chip.Name != "MT25QL256ABA" || !before.Protected || before.StatusRegister == 0 {
			t.Errorf("Status = %+v", before)
		}
		if before.Volume.JournalUnits == 0 || before.Volume.TotalBlocks != testRegion/flashmap.EraseSize {
			t.Errorf("Volume = %+v", before.Volume)
		}
		if before.IO.Erases == 0 || before.IO.Programs == 0 {
			t.Errorf("the format left no counters: %+v", before.IO)
		}
		for i := range 5 {
			if err := s.KV().Set("k", bytes.Repeat([]byte{byte(i)}, 100)); err != nil {
				t.Fatal(err)
			}
		}
		after := s.Status()
		if after.Volume.JournalUsedUnits != before.Volume.JournalUsedUnits+5 || after.IO.ProgramBytes <= before.IO.ProgramBytes {
			t.Errorf("after five writes: %+v, before %+v", after, before)
		}
	})
}

func TestCompactionKeepsTheConfiguration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chip := newChip()
		s := mounted(t, chip)
		units := s.Status().Volume.JournalUnits
		for i := range units + 10 {
			if err := s.KV().Set("sys.hostname", []byte{byte(i)}); err != nil {
				t.Fatalf("Set #%d: %v", i, err)
			}
		}
		st := s.Status()
		if st.Volume.Compactions != 1 {
			t.Errorf("Compactions = %d, want 1", st.Volume.Compactions)
		}
		again := mounted(t, chip)
		if v, err := again.KV().Get("sys.hostname"); err != nil || len(v) != 1 || int(v[0]) != (units+9)&0xff {
			t.Errorf("after the compaction and a remount: %v, %v", v, err)
		}
		if v := chip.Violations(); len(v) != 0 {
			t.Errorf("chip violations: %v", v)
		}
	})
}

// TestPowerCutAtEveryStep cuts the power during each program and erase of a
// format and of a configuration change, at several points of the command, and
// checks that the next boot mounts a volume, never touches the firmware, and
// has either the old value or the new one.
func TestPowerCutAtEveryStep(t *testing.T) {
	for _, frac := range []float64{0, 0.5, 1} {
		t.Run("", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { cutMatrix(t, frac) })
		})
	}
}

func cutMatrix(t *testing.T, frac float64) {
	const regionBase = testChip - testRegion
	chip := newChip()
	boot := bytes.Clone(chip.Data()[:flashmap.FirmwareSize])

	// A volume that holds the old value, and the work a change does.
	old := mounted(t, chip)
	if err := old.KV().Set("sys.hostname", []byte("old")); err != nil {
		t.Fatal(err)
	}
	withOld := bytes.Clone(chip.Data()[regionBase:])
	blank := bytes.Repeat([]byte{0xff}, testRegion)

	// outside fails the test if the chip accepted a program or an erase
	// below the store area since the last call; comparing the whole firmware
	// area at every step would take minutes under the race detector.
	seen := 0
	outside := func(step int) {
		t.Helper()
		ops := chip.Ops()
		for _, op := range ops[seen:] {
			if op.Addr < regionBase {
				t.Fatalf("step %d: %s at %#x is outside the store area", step, op.Kind, op.Addr)
			}
		}
		seen = len(ops)
	}
	defer func() {
		if !bytes.Equal(boot, chip.Data()[:flashmap.FirmwareSize]) {
			t.Error("the firmware area changed")
		}
	}()

	// restore puts the store area back as it was and powers the chip on.
	restore := func(area []byte) {
		copy(chip.Data()[regionBase:], area)
		chip.PowerCutAfter(0, 0)
		chip.PowerOn()
	}
	// check boots from what the cut left.
	check := func(step int, allowed ...string) {
		t.Helper()
		chip.PowerOn()
		s, err := Attach(testConfig(chip))
		if err != nil {
			t.Fatalf("step %d: Attach: %v", step, err)
		}
		if err := s.Mount(); err != nil {
			t.Fatalf("step %d: Mount after the cut: %v", step, err)
		}
		outside(step)
		if len(allowed) == 0 {
			return
		}
		got := "<none>"
		if v, err := s.KV().Get("sys.hostname"); err == nil {
			got = string(v)
		}
		if !slices.Contains(allowed, got) {
			t.Fatalf("step %d: hostname %q, want one of %q", step, got, allowed)
		}
	}

	// Cuts during a change of the value.
	change := func(work func(*Store) error, allowed ...string) {
		for step := 1; ; step++ {
			restore(withOld)
			s := mounted(t, chip)
			chip.PowerCutAfter(step, frac)
			if work(s) == nil {
				if step < 3 {
					t.Fatalf("the work needed %d ops, too few to be a test", step-1)
				}
				return
			}
			check(step, allowed...)
		}
	}
	change(func(s *Store) error { return s.KV().Set("sys.hostname", []byte("new")) }, "old", "new")
	change(func(s *Store) error { return s.KV().Delete("sys.hostname") }, "old", "<none>")

	// Cuts during the first format of a blank flash.
	for step := 1; ; step++ {
		restore(blank)
		s, err := Attach(testConfig(chip))
		if err != nil {
			t.Fatal(err)
		}
		chip.PowerCutAfter(step, frac)
		if err := s.Mount(); err == nil {
			if step < 10 {
				t.Fatalf("a format needed only %d ops", step-1)
			}
			return
		}
		check(step)
	}
}

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// sumOf returns a Checksum that adds up the words of the chip as the DMA does.
func sumOf(chip *spinortest.Chip) func(off int64, n int) (uint32, error) {
	return func(off int64, n int) (uint32, error) {
		var sum uint32
		for _, w := range chip.Data()[off : off+int64(n)] {
			sum += uint32(w)
		}
		return sum, nil
	}
}

func TestBootCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chip := newChip()
		cfg := testConfig(chip)
		cfg.Checksum = sumOf(chip)
		s, err := Attach(cfg)
		if err != nil {
			t.Fatal(err)
		}
		first, changed, err := s.CheckBoot()
		if err != nil || changed {
			t.Fatalf("first check = %#x, %v, %v", first, changed, err)
		}
		if _, changed, _ := s.CheckBoot(); changed {
			t.Error("an unchanged boot area reads as changed")
		}
		chip.Data()[flashmap.FirmwareSize-1] ^= 1
		sum, changed, err := s.CheckBoot()
		if err != nil || !changed || sum == first {
			t.Errorf("after a write: %#x, %v, %v", sum, changed, err)
		}
		if b := s.Status().Boot; b.Checks != 3 || b.Changed != 1 || b.Sum != first {
			t.Errorf("Boot = %+v", b)
		}
		if out := Report(s.Status()); !strings.Contains(out, "CHANGED in 1 of the checks") {
			t.Errorf("report:\n%s", out)
		}
	})
}

func TestBootCheckNeedsAController(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := Attach(testConfig(newChip()))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.CheckBoot(); err == nil {
			t.Error("CheckBoot without a Checksum succeeded")
		}
	})
}

func TestBootCheckError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chip := newChip()
		cfg := testConfig(chip)
		boom := errors.New("dma stuck")
		cfg.Checksum = func(int64, int) (uint32, error) { return 0, boom }
		s, err := Attach(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.CheckBoot(); !errors.Is(err, boom) {
			t.Errorf("error = %v", err)
		}
		if out := Report(s.Status()); !strings.Contains(out, "not added up: dma stuck") {
			t.Errorf("report:\n%s", out)
		}
	})
}

func TestServiceChecksTheBootAreaOnItsSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chip := newChip()
		cfg := testConfig(chip)
		cfg.Checksum = sumOf(chip)
		s, err := Attach(cfg)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		svc := s.Service(ServiceConfig{Delay: 5 * time.Second, Interval: time.Hour})
		go func() { done <- svc.Start(ctx) }()

		time.Sleep(4 * time.Second)
		synctest.Wait()
		if n := s.Status().Boot.Checks; n != 0 {
			t.Errorf("%d checks before the delay", n)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if n := s.Status().Boot.Checks; n != 1 {
			t.Errorf("%d checks after the delay, want 1", n)
		}
		chip.Data()[100] ^= 0xff
		time.Sleep(time.Hour)
		synctest.Wait()
		if b := s.Status().Boot; b.Checks != 2 || b.Changed != 1 {
			t.Errorf("after an hour and a write: %+v", b)
		}
		cancel()
		if err := <-done; err != nil {
			t.Errorf("service returned %v", err)
		}
		if svc.Name() != "store" {
			t.Errorf("Name = %q", svc.Name())
		}
	})
}

// TestQuiesce: before a reset the erase or write that runs ends and none follows
// it.
func TestQuiesce(t *testing.T) {
	for name, op := range map[string]func(*cfgstore.Store) error{
		"erase": func(kv *cfgstore.Store) error { return kv.EraseDeleted() },
		"write": func(kv *cfgstore.Store) error { return kv.Set("key", []byte("value")) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				chip := newChip()
				s := mounted(t, chip)
				// The driver holds its lock meanwhile, so ask the chip.
				busy := func() bool {
					t.Helper()
					st := make([]byte, 1)
					if err := chip.Command([]byte{0x05}, st); err != nil {
						t.Fatal(err)
					}
					return st[0]&1 != 0
				}
				done := make(chan error, 1)
				go func() { done <- op(s.KV()) }()
				for deadline := time.Now().Add(time.Second); !busy(); time.Sleep(10 * time.Microsecond) {
					if time.Now().After(deadline) {
						t.Fatal("the chip did not get busy")
					}
				}
				start := time.Now()
				if !s.Quiesce() {
					t.Fatal("Quiesce gave up")
				}
				if took := time.Since(start); took == 0 || took > time.Second {
					t.Errorf("Quiesce took %v", took)
				}
				if busy() {
					t.Error("the chip is busy after Quiesce")
				}
				ops := len(chip.Ops())
				time.Sleep(time.Minute)
				if n := len(chip.Ops()); n != ops {
					t.Errorf("%d erases or writes after Quiesce", n-ops)
				}
				<-s.win.busy
				if err := <-done; err != nil {
					t.Error(err)
				}
			})
		})
	}
}

// TestQuiesceGivesUp: a chip that hangs does not keep the BMC from its reset.
func TestQuiesceGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := mounted(t, newChip())
		s.win.busy <- struct{}{}
		start := time.Now()
		if s.Quiesce() {
			t.Error("Quiesce did not wait")
		}
		if took := time.Since(start); took != quiesceTimeout {
			t.Errorf("Quiesce took %v, want %v", took, quiesceTimeout)
		}
	})
}

// panicBus is a chip whose bus panics while broken is set.
type panicBus struct {
	*spinortest.Chip
	broken bool
}

func (b *panicBus) Command(tx, rx []byte) error {
	if b.broken {
		panic("flash driver")
	}
	return b.Chip.Command(tx, rx)
}

// TestPanicLeavesNothingHeld: after a panic of the flash driver the service that
// starts again can write.
func TestPanicLeavesNothingHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := &panicBus{Chip: newChip()}
		s, err := Attach(testConfig(bus))
		if err != nil {
			t.Fatal(err)
		}
		bus.broken = true
		func() {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			_ = s.win.EraseBlock(0)
		}()
		bus.broken = false
		if !s.Quiesce() {
			t.Error("the erase that panicked still counts as running")
		}
	})
}
