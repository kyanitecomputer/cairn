// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package blobkv

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"

	"src.kyanite.computer/core/pqtls"
)

var errNotFound = errors.New("not found")

// memKV is a KV with the record limit of a flash page, that can be made to
// fail the nth write from now on.
type memKV struct {
	m        map[string][]byte
	limit    int
	failAt   int // the write that fails, counted from 1; 0 never
	writes   int
	getError error
}

func newMemKV() *memKV { return &memKV{m: map[string][]byte{}, limit: 256} }

func (k *memKV) Get(key string) ([]byte, error) {
	if k.getError != nil {
		return nil, k.getError
	}
	v, ok := k.m[key]
	if !ok {
		return nil, errNotFound
	}
	return slices.Clone(v), nil
}

func (k *memKV) Keys() ([]string, error) {
	if k.getError != nil {
		return nil, k.getError
	}
	return keys(k), nil
}

func (k *memKV) Set(key string, val []byte) error {
	k.writes++
	if k.failAt != 0 && k.writes == k.failAt {
		return errors.New("write failed")
	}
	if len(key)+len(val) > k.limit {
		return fmt.Errorf("record of %d bytes too large", len(key)+len(val))
	}
	k.m[key] = slices.Clone(val)
	return nil
}

func (k *memKV) Delete(key string) error {
	if _, ok := k.m[key]; !ok {
		return errNotFound
	}
	delete(k.m, key)
	return nil
}

func newStore(t *testing.T, kv *memKV) *Store {
	t.Helper()
	s, err := New(Config{KV: kv, IsNotFound: func(err error) bool { return errors.Is(err, errNotFound) }})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRoundTrip(t *testing.T) {
	for _, n := range []int{0, 1, DefaultChunkSize - 1, DefaultChunkSize, DefaultChunkSize + 1, 5000, 7000} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s := newStore(t, newMemKV())
			want := bytes.Repeat([]byte{0xa5, 0x5a, 0x01}, n/3+1)[:n]
			if err := s.Save("cert", want); err != nil {
				t.Fatal(err)
			}
			got, err := s.Load("cert")
			if err != nil || !bytes.Equal(got, want) || got == nil {
				t.Errorf("Load = %d bytes, %v, want %d bytes", len(got), err, n)
			}
		})
	}
}

func TestLoadAbsent(t *testing.T) {
	s := newStore(t, newMemKV())
	if got, err := s.Load("nothing"); got != nil || err != nil {
		t.Errorf("Load = %v, %v, want nil, nil", got, err)
	}
}

func TestLoadStoreFailure(t *testing.T) {
	kv := newMemKV()
	s := newStore(t, kv)
	if err := s.Save("a", []byte("value")); err != nil {
		t.Fatal(err)
	}
	kv.getError = errors.New("flash unreadable")
	if got, err := s.Load("a"); err == nil || errors.Is(err, ErrCorrupt) || got != nil {
		t.Errorf("Load = %v, %v: a failing store is neither absent nor corrupt", got, err)
	}
}

func TestSaveReplacesAndDropsOldChunks(t *testing.T) {
	kv := newMemKV()
	s := newStore(t, kv)
	big := bytes.Repeat([]byte("x"), 1000)
	if err := s.Save("a", big); err != nil {
		t.Fatal(err)
	}
	if err := s.Save("a", []byte("small")); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load("a")
	if err != nil || string(got) != "small" {
		t.Fatalf("Load = %q, %v", got, err)
	}
	// The head and one chunk are left.
	if len(kv.m) != 2 {
		t.Errorf("%d records left, want 2: %v", len(kv.m), keys(kv))
	}
}

func keys(kv *memKV) []string {
	var ks []string
	for k := range kv.m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

// TestSaveInterrupted fails each write of a replacement in turn: the old value
// must still load, and a later save must work.
func TestSaveInterrupted(t *testing.T) {
	old := bytes.Repeat([]byte("old"), 200)
	repl := bytes.Repeat([]byte("new!"), 300)
	probe := newMemKV()
	ps := newStore(t, probe)
	if err := ps.Save("a", old); err != nil {
		t.Fatal(err)
	}
	before := probe.writes
	if err := ps.Save("a", repl); err != nil {
		t.Fatal(err)
	}
	total := probe.writes - before
	for fail := 1; fail <= total; fail++ {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			kv := newMemKV()
			s := newStore(t, kv)
			if err := s.Save("a", old); err != nil {
				t.Fatal(err)
			}
			kv.writes, kv.failAt = 0, fail
			err := s.Save("a", repl)
			got, lerr := s.Load("a")
			if lerr != nil {
				t.Fatalf("Load after a failed save: %v", lerr)
			}
			want := old
			if err == nil {
				want = repl
			}
			if !bytes.Equal(got, want) {
				t.Errorf("save error %v: Load holds the wrong value", err)
			}
			kv.failAt = 0
			if err := s.Save("a", repl); err != nil {
				t.Fatalf("later save: %v", err)
			}
			if got, err := s.Load("a"); err != nil || !bytes.Equal(got, repl) {
				t.Errorf("Load after the later save = %v", err)
			}
		})
	}
}

// cutKV is a store whose power is cut after n writes and deletes.
type cutKV struct {
	*memKV
	n int
}

func (k *cutKV) spend() error {
	if k.n == 0 {
		return errors.New("no power")
	}
	k.n--
	return nil
}

func (k *cutKV) Set(key string, val []byte) error {
	if err := k.spend(); err != nil {
		return err
	}
	return k.memKV.Set(key, val)
}

func (k *cutKV) Delete(key string) error {
	if err := k.spend(); err != nil {
		return err
	}
	return k.memKV.Delete(key)
}

// TestPowerCutLeavesNothing cuts the power at every step of a save that
// replaces a value, and of a delete. After the next start only the records of
// the value that loads are there, and what others keep in the store.
func TestPowerCutLeavesNothing(t *testing.T) {
	long, short := bytes.Repeat([]byte("k"), 900), bytes.Repeat([]byte("n"), 200)
	for _, tc := range []struct {
		name string
		old  []byte
		do   func(*Store) error
	}{
		{"shorter", long, func(s *Store) error { return s.Save("dev.tls.p384", short) }},
		{"longer", short, func(s *Store) error { return s.Save("dev.tls.p384", long) }},
		{"first", nil, func(s *Store) error { return s.Save("dev.tls.p384", long) }},
		{"delete", long, func(s *Store) error { return s.Delete("dev.tls.p384") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for n := 0; ; n++ {
				kv := newMemKV()
				s := newStore(t, kv)
				if tc.old != nil {
					if err := s.Save("dev.tls.p384", tc.old); err != nil {
						t.Fatal(err)
					}
				}
				if err := s.Save("dev.tls", short); err != nil {
					t.Fatal(err)
				}
				kv.m["sys.mgmt_ip"] = []byte("10.0.0.1/24")
				cut := &cutKV{memKV: kv, n: n}
				s.cfg.KV = cut
				_ = tc.do(s)
				done := cut.n > 0

				s = newStore(t, kv)
				got, err := s.Load("dev.tls.p384")
				if err != nil {
					t.Fatalf("cut after %d: Load: %v", n, err)
				}
				want := 0
				if got != nil {
					want = 1 + (len(got)+DefaultChunkSize-1)/DefaultChunkSize
				}
				want += 1 + 2 + 1 // the other value and the setting
				if len(kv.m) != want {
					t.Errorf("cut after %d: %d records, want %d: %v", n, len(kv.m), want, keys(kv))
				}
				if other, err := s.Load("dev.tls"); err != nil || !bytes.Equal(other, short) {
					t.Errorf("cut after %d: the other value = %d bytes, %v", n, len(other), err)
				}
				if done {
					return
				}
			}
		})
	}
}

func TestCorrupt(t *testing.T) {
	data := bytes.Repeat([]byte("abc"), 200)
	tests := []struct {
		name   string
		damage func(kv *memKV)
	}{
		{"missing chunk", func(kv *memKV) { delete(kv.m, "a.1.2") }},
		{"changed chunk", func(kv *memKV) { kv.m["a.1.1"][0] ^= 1 }},
		{"short chunk", func(kv *memKV) { kv.m["a.1.1"] = kv.m["a.1.1"][1:] }},
		{"garbage head", func(kv *memKV) { kv.m["a"] = []byte("garbage") }},
		{"huge head", func(kv *memKV) { kv.m["a"] = []byte("blob1 1 99999999 5 " + string(bytes.Repeat([]byte("0"), 64))) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kv := newMemKV()
			s := newStore(t, kv)
			if err := s.Save("a", data); err != nil {
				t.Fatal(err)
			}
			tt.damage(kv)
			if got, err := s.Load("a"); !errors.Is(err, ErrCorrupt) || got != nil {
				t.Errorf("Load = %d bytes, %v, want ErrCorrupt", len(got), err)
			}
			// The caller can replace what it cannot read.
			if err := s.Save("a", data); err != nil {
				t.Fatalf("Save over a corrupt value: %v", err)
			}
			if got, err := s.Load("a"); err != nil || !bytes.Equal(got, data) {
				t.Errorf("Load after replacing = %v", err)
			}
		})
	}
}

// TestHugeHead: a head that claims more than its chunks can hold does not
// make Load allocate it.
func TestHugeHead(t *testing.T) {
	kv := newMemKV()
	s := newStore(t, kv)
	kv.m["a"] = []byte("blob1 1 0 2147483647 " + strings.Repeat("0", 64))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, err := s.Load("a")
	runtime.ReadMemStats(&after)
	if !errors.Is(err, ErrCorrupt) || got != nil {
		t.Errorf("Load = %d bytes, %v, want ErrCorrupt", len(got), err)
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 1<<20 {
		t.Errorf("Load allocated %d bytes", n)
	}
}

func TestDelete(t *testing.T) {
	kv := newMemKV()
	s := newStore(t, kv)
	if err := s.Delete("a"); err != nil {
		t.Errorf("Delete of an absent value: %v", err)
	}
	if err := s.Save("a", bytes.Repeat([]byte("z"), 500)); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("a"); err != nil {
		t.Fatal(err)
	}
	if len(kv.m) != 0 {
		t.Errorf("records left: %v", keys(kv))
	}
	if got, err := s.Load("a"); got != nil || err != nil {
		t.Errorf("Load after Delete = %v, %v", got, err)
	}
}

func TestTooLarge(t *testing.T) {
	s := newStore(t, newMemKV())
	if err := s.Save("a", make([]byte, maxChunks*DefaultChunkSize+1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("Save = %v, want ErrTooLarge", err)
	}
}

func TestConfig(t *testing.T) {
	notFound := func(error) bool { return false }
	tests := []struct {
		name string
		cfg  Config
		ok   bool
	}{
		{"valid", Config{KV: newMemKV(), IsNotFound: notFound}, true},
		{"no store", Config{IsNotFound: notFound}, false},
		{"no not-found test", Config{KV: newMemKV()}, false},
		{"tiny chunks", Config{KV: newMemKV(), IsNotFound: notFound, ChunkSize: 4}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := New(tt.cfg); (err == nil) != tt.ok || err != nil && !errors.Is(err, ErrBadConfig) {
				t.Errorf("New = %v, want ok %v", err, tt.ok)
			}
		})
	}
}

func TestValue(t *testing.T) {
	s := newStore(t, newMemKV())
	v := Value{s, "accounts"}
	if got, err := v.Load(); got != nil || err != nil {
		t.Fatalf("Load = %v, %v", got, err)
	}
	if err := v.Save([]byte("db")); err != nil {
		t.Fatal(err)
	}
	if got, err := v.Load(); string(got) != "db" || err != nil {
		t.Errorf("Load = %q, %v", got, err)
	}
}

func FuzzParseHead(f *testing.F) {
	f.Add("blob1 1 2 300 " + string(bytes.Repeat([]byte("a"), 64)))
	f.Add("")
	f.Add("blob1 -1 -1 -1 x")
	f.Fuzz(func(t *testing.T, s string) {
		h, ok := parseHead([]byte(s))
		if ok && (h.chunks < 0 || h.chunks > maxChunks || h.size < 0) {
			t.Fatalf("parseHead(%q) = %+v out of range", s, h)
		}
		if ok {
			if h2, ok2 := parseHead([]byte(h.String())); !ok2 || h2 != h {
				t.Fatalf("head does not round-trip: %+v", h)
			}
		}
	})
}

func TestCerts(t *testing.T) {
	kv := newMemKV()
	c := Certs{Store: newStore(t, kv)}
	long := bytes.Repeat([]byte("c"), 1000)
	if err := c.Set("cert", long); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Get("cert"); err != nil || !bytes.Equal(got, long) {
		t.Fatalf("Get = %d bytes, %v", len(got), err)
	}
	if got, err := c.Get("absent"); err != nil || got != nil {
		t.Errorf("Get of an absent key = %v, %v, want nil, nil", got, err)
	}
	kv.m["cert"] = []byte("garbage")
	if _, err := c.Get("cert"); !errors.Is(err, pqtls.ErrCorrupt) || !errors.Is(err, ErrCorrupt) {
		t.Errorf("Get of a damaged value = %v, want pqtls.ErrCorrupt and ErrCorrupt", err)
	}
	if err := c.Set("cert", long); err != nil {
		t.Fatal(err)
	}
	if err := c.Set("cert", nil); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Get("cert"); err != nil || got != nil {
		t.Errorf("Get after clearing = %v, %v", got, err)
	}
}

// TestCertsProvision: pqtls keeps its certificates in the store, loads them at
// the next start and replaces a damaged one.
func TestCertsProvision(t *testing.T) {
	kv := newMemKV()
	cfg := pqtls.DefaultDeviceConfig("bmc")
	cfg.Store = Certs{Store: newStore(t, kv)}
	first, res, err := pqtls.Provision(cfg)
	if err != nil || res.Generated != 2 || !res.Persisted || res.Corrupt {
		t.Fatalf("first start: %d certificates, %+v, %v", len(first), res, err)
	}
	again, res, err := pqtls.Provision(cfg)
	if err != nil || res.Generated != 0 || !bytes.Equal(again[0].Certificate[0], first[0].Certificate[0]) {
		t.Fatalf("second start: %+v, %v", res, err)
	}
	kv.m["pqtls.cert.p384"] = []byte("garbage")
	_, res, err = pqtls.Provision(cfg)
	if err != nil || res.Generated != 1 || !res.Corrupt || !res.Persisted {
		t.Fatalf("after damage: %+v, %v", res, err)
	}
}
