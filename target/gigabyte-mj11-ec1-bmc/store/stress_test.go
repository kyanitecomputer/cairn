// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package store

import (
	"context"
	"testing"
	"testing/synctest"
)

// TestStressSurvivesPowerCuts cuts the power at steps that are spread over a
// run with compactions: everything acknowledged has to be there after it.
func TestStressSurvivesPowerCuts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chip := newChip()
		var acked, cuts uint64
		for step := 1; step < 12000; step += 1009 {
			s := mounted(t, chip)
			last, err := StressCheck(s.KV())
			if err != nil || last < acked || last > acked+1 {
				t.Fatalf("before step %d: StressCheck() = %d, %v, acknowledged was %d", step, last, err, acked)
			}
			chip.PowerCutAfter(step, 0.5)
			if err := Stress(t.Context(), s.KV(), func(n uint64) { acked = n }); err == nil {
				t.Fatal("the stress ended without an error")
			}
			cuts++
			chip.PowerOn()
		}
		s := mounted(t, chip)
		if c := s.Status().Volume.Compactions; c == 0 || acked == 0 {
			t.Errorf("%d cuts, %d records, %d compactions: too few to be a test", cuts, acked, c)
		}
	})
}

func TestStressCheckFindsALoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := mounted(t, newChip())
		ctx, cancel := context.WithCancel(t.Context())
		if err := Stress(ctx, s.KV(), func(n uint64) {
			if n == 20 {
				cancel()
			}
		}); err != nil {
			t.Fatal(err)
		}
		if n, err := StressCheck(s.KV()); n != 20 || err != nil {
			t.Fatalf("StressCheck() = %d, %v, want 20", n, err)
		}
		val, err := s.KV().Get(stressKey(17))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.KV().Delete(stressKey(17)); err != nil {
			t.Fatal(err)
		}
		if _, err := StressCheck(s.KV()); err == nil {
			t.Error("a lost record was not found")
		}
		val[100] ^= 1
		if err := s.KV().Set(stressKey(17), val); err != nil {
			t.Fatal(err)
		}
		if _, err := StressCheck(s.KV()); err == nil {
			t.Error("a changed record was not found")
		}
		if err := StressClean(s.KV()); err != nil {
			t.Fatal(err)
		}
		if n, err := StressCheck(s.KV()); n != 0 || err != nil {
			t.Errorf("StressCheck() after the clean = %d, %v", n, err)
		}
	})
}
