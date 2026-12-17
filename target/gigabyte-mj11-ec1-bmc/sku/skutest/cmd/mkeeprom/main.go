// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Command mkeeprom writes a synthetic MJ11-EC1 SKU EEPROM image, for
// attaching to an emulator's I2C8 at address 0x51.
//
//	go run ./target/gigabyte-mj11-ec1-bmc/sku/skutest/cmd/mkeeprom -o sku.bin
package main

import (
	"flag"
	"fmt"
	"os"

	"src.kyanite.computer/cairn/pkg/fru"
	"src.kyanite.computer/cairn/pkg/fru/frutest"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku/skutest"
)

func main() {
	out := flag.String("o", "sku.bin", "output file")
	size := flag.Int("size", 32768, "EEPROM size in bytes")
	dedicated := flag.String("dedicated", skutest.DedicatedMAC, "Interface1 (dedicated port) MAC")
	shared := flag.String("shared", skutest.SharedMAC, "Interface2 (shared NC-SI port) MAC")
	flag.Parse()

	// The empty NVRAM_MAC00.dat entry is what the vendor image on a real unit has.
	img := skutest.Build(*size,
		skutest.Part{Name: sku.XMLEntry, Data: skutest.Gzip(skutest.XML(*dedicated, *shared))},
		skutest.Part{Name: "NVRAM_MAC00.dat"})
	addFRU(img)
	if _, err := sku.Parse(img); err != nil {
		fmt.Fprintln(os.Stderr, "mkeeprom:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*out, img, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "mkeeprom:", err)
		os.Exit(1)
	}
}

// addFRU puts synthetic IPMI FRUs where the vendor keeps them, as far as the
// image reaches: board and project FRU at 0x4000 and 0x4400, nothing at
// 0x4800. The serial numbers are made up.
func addFRU(img []byte) {
	if len(img) < 0x4800 {
		return
	}
	board := frutest.Info(fru.Board, 25, 0, frutest.Text("TESTCO"), frutest.Text("TEST-BOARD"),
		frutest.Text("SYNTH-BOARD-SN"), frutest.Text("BP-0001"), frutest.Empty)
	product := frutest.Info(fru.Product, 25, 0, frutest.Text("TESTCO"), frutest.Text("TEST-PRODUCT"),
		frutest.Text("PP-0001"), frutest.Text("01"), frutest.Text("SYNTH-PRODUCT-SN"), frutest.Text("SYNTH-TAG"), frutest.Empty)
	chassis := frutest.Info(fru.Chassis, 17, 0, frutest.Text("CP-0001"), frutest.Text("SYNTH-CHASSIS-SN"))
	copy(img[0x4000:], frutest.Image(1024, frutest.Layout{Chassis: 8, Board: 48, Product: 128}, nil, chassis, board, product, nil))
	copy(img[0x4400:], frutest.Image(1024, frutest.Layout{Board: 8, Multi: 128}, nil, nil, board, nil,
		frutest.Record(0xc0, true, []byte("synthetic"))))
}
