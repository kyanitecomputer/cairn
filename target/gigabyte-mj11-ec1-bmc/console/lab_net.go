// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && lab

package console

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	tboard "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"

	mjnet "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/net"
)

func init() {
	labNet["delay"] = labNetSub{
		run:      netDelay,
		usage:    "delay [rx|tx [from [to [step [ms]]]]]",
		help:     "net delay sweeps the RGMII clock delay",
		complete: []string{"rx", "tx"},
	}
}

// netDelay shows the RGMII clock delays of MAC2, or sweeps one of them. Any key
// stops a sweep; the original delay is restored in every case.
func netDelay(n *mjnet.Net, args []string) (string, error) {
	cur, err := n.Delays()
	if err != nil {
		return "", err
	}
	if len(args) == 0 {
		return fmt.Sprintf("MAC2 RGMII clock delay (SCU48): tx %s, rx %s\n"+
			"a value is six bits: bit 5 inverts the clock, bits 4:0 are the stage, 0.12 ns each (typ.)\n"+
			"usage: net delay rx|tx [from [to [step [window_ms]]]]  (default 0 63 4 1500; any key stops)",
			delayText(cur.TX), delayText(cur.RX)), nil
	}
	cfg := mjnet.SweepConfig{Which: args[0], To: 63}
	nums := make([]uint64, 0, 4)
	for _, a := range args[1:] {
		v, err := strconv.ParseUint(a, 10, 16)
		if err != nil {
			return "", fmt.Errorf("invalid number %q", a)
		}
		nums = append(nums, v)
	}
	if len(nums) > 4 {
		return netUsage(), nil
	}
	for i, v := range nums {
		switch i {
		case 0:
			cfg.From = uint8(min(v, 255))
		case 1:
			cfg.To = uint8(min(v, 255))
		case 2:
			cfg.Step = uint8(min(v, 255))
		case 3:
			cfg.Window = time.Duration(v) * time.Millisecond
		}
	}
	if err := cfg.Normalize(); err != nil {
		return "", err
	}

	out := func(line string) { tboard.UART5.Write([]byte(line + "\r\n")) }
	out(fmt.Sprintf("sweeping the %s delay of MAC2 (now %s), any key stops; the original value is restored", cfg.Which, delayText(map[string]uint8{mjnet.SweepRX: cur.RX, mjnet.SweepTX: cur.TX}[cfg.Which])))
	out(mjnet.FormatSweepHeader(cfg.Which))
	abort := func() bool { _, ok := tboard.UART5.Rx(); return ok }
	rows, err := n.Sweep(cfg, abort, func(r mjnet.SweepRow) { out(mjnet.FormatSweepRow(r)) })
	now, derr := n.Delays()
	var b strings.Builder
	fmt.Fprintf(&b, "%d values tried; delay now tx %s, rx %s", len(rows), delayText(now.TX), delayText(now.RX))
	if derr != nil {
		fmt.Fprintf(&b, " (read back failed: %v)", derr)
	}
	b.WriteString("\n" + mjnet.SweepNote)
	return b.String(), err
}

func delayText(v uint8) string {
	return fmt.Sprintf("%d (invert %d, stage %d)", v, v>>5&1, v&0x1f)
}
