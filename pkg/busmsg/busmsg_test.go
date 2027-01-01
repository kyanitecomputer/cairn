// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package busmsg_test

import (
	"errors"
	"fmt"
	"testing"

	"src.kyanite.computer/cairn/pkg/busmsg"
)

func TestPrefix(t *testing.T) {
	if p, err := busmsg.Prefix("local", "bmc1"); err != nil || p != "kyanite.local.bmc1." {
		t.Errorf("Prefix = %q, %v", p, err)
	}
	for _, bad := range []string{"", "a.b", "*", ">", "a b"} {
		if _, err := busmsg.Prefix("local", bad); !errors.Is(err, busmsg.ErrSubject) {
			t.Errorf("Prefix(%q) = %v", bad, err)
		}
	}
}

type message struct{ err error }

func (m message) MarshalVT() ([]byte, error) { return []byte("m"), m.err }

func TestErrorsCrossTheBus(t *testing.T) {
	errBusy, errOther := errors.New("busy"), errors.New("other")
	codes := busmsg.Codes{"busy": errBusy}
	if m := codes.Reply(message{}); string(m.Data) != "m" || codes.Check(m) != nil {
		t.Errorf("Reply = %q, %v", m.Data, codes.Check(m))
	}
	err := codes.Check(codes.Refuse(fmt.Errorf("not now: %w", errBusy)))
	if !errors.Is(err, errBusy) || err.Error() != "not now: busy" || !busmsg.Refused(err) {
		t.Errorf("Check = %v", err)
	}
	if err := codes.Check(codes.Reply(message{errOther})); errors.Is(err, errBusy) || !busmsg.Refused(err) || err.Error() != "other" {
		t.Errorf("Check = %v", err)
	}
	if busmsg.Refused(errOther) {
		t.Error("an error of the bus counts as an answer")
	}
}
