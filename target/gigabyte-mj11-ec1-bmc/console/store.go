// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build tamago

package console

import (
	"fmt"
	"time"

	"src.kyanite.computer/core/console"

	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/flashmap"
	mjstore "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/store"
)

// storeCmd reports on the flash store, adds up the boot area to show that
// nothing wrote it, and formats a volume that did not mount.
func storeCmd(opt Options) console.Command {
	const usage = "usage: store [status] | check | format confirm"
	return console.Command{
		Name: "store",
		Help: "store [status|check|format confirm] — flash store: region, chip, journal; check sums the boot area; format erases an unmountable volume",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"status", "check", "format"}
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			s := opt.Store
			if s == nil {
				return "store: the boot flash did not come up; the configuration is volatile (see the boot log)", nil
			}
			if len(args) == 0 {
				args = []string{"status"}
			}
			switch {
			case args[0] == "status" && len(args) == 1:
				return mjstore.Report(s.Status()), nil
			case args[0] == "check" && len(args) == 1:
				start := time.Now()
				sum, changed, err := s.CheckBoot()
				if err != nil {
					return "", err
				}
				note := "the same as at the first check since boot"
				if changed {
					note = "DIFFERENT from the first check since boot: something wrote the boot area"
				}
				return fmt.Sprintf("boot area, first %d KiB: word sum %#08x, %s (%s)",
					flashmap.FirmwareSize>>10, sum, note, time.Since(start).Round(time.Millisecond)), nil
			case args[0] == "format" && len(args) == 2 && args[1] == "confirm":
				if err := s.Format(); err != nil {
					return "", err
				}
				return "store area erased and formatted; reboot to mount it", nil
			}
			return usage, nil
		},
	}
}
