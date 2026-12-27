// SPDX-License-Identifier: Apache-2.0 OR MIT

package main

import "dagger/cairn/internal/dagger"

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

// smokeImageAST2700 builds the A1 image with stand-ins for the prebuilts.
func (m *Cairn) smokeImageAST2700(s *sources, t buildTarget) *dagger.Directory {
	const name = "smoke.pflash"
	firmware := m.bootMCUFirmwareELF(stagexRust,
		orRepo(nil, "mcu-runtime", branchMain),
		orRepo(nil, "aspeed-rs", branchMain),
		orRepo(nil, "aspeed-data", branchMain))
	image := stitchA1(m.bootMCU(m.imageContainer(s, smokePrebuilts()), firmware), s, t, "", "32M", name)
	return dag.Directory().WithFile(name, image.File(name))
}
