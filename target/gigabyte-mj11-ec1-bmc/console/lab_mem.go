// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago && lab

package console

import (
	"fmt"
	"strconv"
	"strings"

	"src.kyanite.computer/aspeed-go/reg"
	"src.kyanite.computer/core/console"
)

func init() {
	labCommands = append(labCommands,
		func(Options) console.Command { return mdCmd() },
		func(Options) console.Command { return mwCmd() })
}

// mdMaxWords caps a single md read so a typo cannot dump megabytes of MMIO.
const mdMaxWords = 64

// AST2500 SPI flash windows: an AHB write there becomes a NOR page program
// while the flash controller is write-enabled.
var flashWindows = [][2]uint64{
	{0x0000_0000, 0x1000_0000},
	{0x2000_0000, 0x3000_0000},
}

// mdCmd implements md <hex-addr> [words]: 32-bit memory/MMIO display. This is a
// bring-up tool (register inspection over the console).
func mdCmd() console.Command {
	return console.Command{
		Name: "md",
		Help: "md <hex-addr> [words] — display 32-bit words (bring-up tool)",
		Run: func(args []string) (string, error) {
			if len(args) < 1 || len(args) > 2 {
				return "usage: md <hex-addr> [words]", nil
			}
			addr, err := parseHex(args[0])
			if err != nil {
				return "", err
			}
			words := 1
			if len(args) == 2 {
				words, err = strconv.Atoi(args[1])
				if err != nil || words < 1 || words > mdMaxWords {
					return fmt.Sprintf("words must be 1..%d", mdMaxWords), nil
				}
			}
			if addr%4 != 0 {
				return "address must be 4-byte aligned", nil
			}
			if addr+uint64(words)*4 > 1<<32 {
				return "range must lie below 4 GiB", nil
			}
			var b strings.Builder
			for i := range words {
				a := addr + uint64(i)*4
				if i%4 == 0 {
					if i > 0 {
						b.WriteByte('\n')
					}
					fmt.Fprintf(&b, "%08x:", a)
				}
				fmt.Fprintf(&b, " %08x", read32(a))
			}
			return b.String(), nil
		},
	}
}

// mwCmd implements mw <hex-addr> <hex-value>: 32-bit memory/MMIO write. It
// refuses the SPI flash windows.
func mwCmd() console.Command {
	return console.Command{
		Name: "mw",
		Help: "mw <hex-addr> <hex-value> — write a 32-bit word (bring-up tool)",
		Run: func(args []string) (string, error) {
			if len(args) != 2 {
				return "usage: mw <hex-addr> <hex-value>", nil
			}
			addr, err := parseHex(args[0])
			if err != nil {
				return "", err
			}
			if addr%4 != 0 {
				return "address must be 4-byte aligned", nil
			}
			if addr >= 1<<32 {
				return "address must lie below 4 GiB", nil
			}
			for _, w := range flashWindows {
				if addr >= w[0] && addr < w[1] {
					return "refusing to write the SPI flash window", nil
				}
			}
			val, err := parseHex(args[1])
			if err != nil {
				return "", err
			}
			if val > 0xffffffff {
				return "value must fit in 32 bits", nil
			}
			write32(addr, uint32(val))
			return fmt.Sprintf("%08x: %08x", addr, read32(addr)), nil
		},
	}
}

func parseHex(s string) (uint64, error) {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X")
	v, err := strconv.ParseUint(s, 16, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid hex %q", s)
	}
	return v, nil
}

//go:nosplit
func read32(addr uint64) uint32 {
	return reg.Read32(uintptr(addr))
}

//go:nosplit
func write32(addr uint64, val uint32) {
	reg.Write32(uintptr(addr), val)
}
