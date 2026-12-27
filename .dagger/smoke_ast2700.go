// SPDX-License-Identifier: Apache-2.0 OR MIT

package main

import (
	"context"

	"dagger/cairn/internal/dagger"
)

const (
	// smokeA1MaxInstructions bounds the run of the AST2700. The first boot
	// takes 26G, nearly all of them waiting for the flash to be erased for the
	// store.
	smokeA1MaxInstructions = "50000000000"
	smokeA1Image           = "smoke.bin"
	smokeA1Reboot          = "#2, reset by software (wdt0)"
	smokeA1Saved           = "saved: hostname"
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

// smokeAST2700 boots the A1 image in femu from the BootMCU to the console, gets an
// address by DHCP, makes an administrator, saves a hostname and restarts the BMC.
// The second boot has to read the hostname back, to know why it started and to
// serve Redfish to the outside.
func (m *Cairn) smokeAST2700(ctx context.Context, s *sources, t buildTarget, femu *dagger.Directory) (string, error) {
	firmware := m.bootMCUFirmwareELF(stagexRust,
		orRepo(nil, "mcu-runtime", branchMain),
		orRepo(nil, "aspeed-rs", branchMain),
		orRepo(nil, "aspeed-data", branchMain))
	image := stitchA1(m.bootMCU(m.imageContainer(s, smokePrebuilts()), firmware), s, t, "", "32M", smokeA1Image)

	run := "femu --machine " + t.femuMachine + " --no-trace --max-instructions " + smokeA1MaxInstructions +
		" --bmc-net user --bmc-hostfwd tcp::8443-:443" +
		serialSends([]string{
			`DHCP lease=show net\r`,
			smokeLease + `=net ping 10.0.2.2\r`,
			smokePing + `=user list\r`,
			smokeNoAdmin + `=user add admin Administrator\r`,
			`New password for admin: =` + redfishPassword + `\r`,
			`Repeat the password: =` + redfishPassword + `\r`,
			smokeServing + `=config set hostname smoke\r`,
			`staged: hostname=config save\r`,
			smokeA1Saved + `=reboot\r`,
			smokeBoot + `=show system\r`,
			smokeA1Reboot + `=config get hostname\r`,
		}) + " /image.bin > /tmp/femu.log 2>&1 &\n" +
		"http=2\n" + smokeRedfish +
		`until grep -q '` + smokeSaved + `' /tmp/femu.log; do
	kill -0 $femu 2>/dev/null || fail "the second boot did not read the hostname back"
	sleep 0.2
done
kill $femu
cat /tmp/femu.log
`
	return dag.Container().
		From(fstartImage).
		WithExec([]string{"sh", "-c", "apt-get update -qq && apt-get install -y -qq --no-install-recommends curl >/dev/null"}).
		WithFile("/usr/local/bin/femu", femuBinary(femu)).
		WithFile("/image.bin", image.File(smokeA1Image)).
		WithExec([]string{"sh", "-c", run}).
		Stdout(ctx)
}
