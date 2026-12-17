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

	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku/skutest"
)

func main() {
	out := flag.String("o", "sku.bin", "output file")
	size := flag.Int("size", 32768, "EEPROM size in bytes")
	dedicated := flag.String("dedicated", skutest.DedicatedMAC, "Interface1 (dedicated port) MAC")
	shared := flag.String("shared", skutest.SharedMAC, "Interface2 (shared NC-SI port) MAC")
	flag.Parse()

	img := skutest.Image(skutest.XML(*dedicated, *shared), *size)
	if _, err := sku.Parse(img); err != nil {
		fmt.Fprintln(os.Stderr, "mkeeprom:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*out, img, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "mkeeprom:", err)
		os.Exit(1)
	}
}
