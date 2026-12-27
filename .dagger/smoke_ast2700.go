// SPDX-License-Identifier: Apache-2.0 OR MIT

package main

import (
	"context"

	"dagger/cairn/internal/dagger"
)

const (
	// smokeA1MaxInstructions bounds each boot of the AST2700. The first one
	// takes 26G, nearly all of them waiting for the flash to be erased for the
	// store.
	smokeA1MaxInstructions = "50000000000"
	smokeA1Image           = "smoke.bin"
	// smokeA1NoNetwork is what user list ends with: femu has another PHY than
	// the board, so the network does not start.
	smokeA1NoNetwork = "Network management: network not started"
	smokeA1Saved     = "saved: hostname"
)

// smokePrebuilts returns files that stand in for the prebuilts of the vendor, which
// must not be redistributed. femu runs neither the Caliptra firmware nor the
// training of the DRAM, it only wants the latter to be there.
func smokePrebuilts() *dagger.Directory {
	dir := dag.Directory()
	for _, name := range []string{
		"caliptra-fw", "dp_fw",
		"ddr4_pmu_train_imem", "ddr4_pmu_train_dmem", "ddr4_2d_pmu_train_imem", "ddr4_2d_pmu_train_dmem",
		"ddr5_pmu_train_imem", "ddr5_pmu_train_dmem",
	} {
		dir = dir.WithNewFile("ast2700a1/"+name+".bin", "stand-in for "+name)
	}
	return dir
}

// smokeAST2700 boots the A1 image in femu from the BootMCU to the console and
// saves a hostname, which a second boot from the same flash has to read back. The
// second boot is another run of femu, as Cairn cannot restart this chip yet.
func (m *Cairn) smokeAST2700(ctx context.Context, s *sources, t buildTarget, femu *dagger.Directory) (string, error) {
	firmware := m.bootMCUFirmwareELF(stagexRust,
		orRepo(nil, "mcu-runtime", branchMain),
		orRepo(nil, "aspeed-rs", branchMain),
		orRepo(nil, "aspeed-data", branchMain))
	image := stitchA1(m.bootMCU(m.imageContainer(s, smokePrebuilts()), firmware), s, t, "", "32M", smokeA1Image)

	base := "femu --machine " + t.femuMachine + " --no-trace --max-instructions " + smokeA1MaxInstructions
	first := base + " --save-flash /tmp/flash.bin" + serialSends([]string{
		smokeBoot + `=user list\r`,
		smokeA1NoNetwork + `=config set hostname smoke\r`,
		`staged: hostname=config save\r`,
	}) + " --expect-serial '" + smokeA1Saved + "' /image.bin"
	second := base + serialSends([]string{smokeBoot + `=config get hostname\r`}) +
		" --expect-serial '" + smokeSaved + "' /tmp/flash.bin"
	return dag.Container().
		From(fstartImage).
		WithFile("/usr/local/bin/femu", femuBinary(femu)).
		WithFile("/image.bin", image.File(smokeA1Image)).
		WithExec([]string{"sh", "-c", "{ " + first + " && " + second + "; } 2>&1"}).
		Stdout(ctx)
}
