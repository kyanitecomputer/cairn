// SPDX-License-Identifier: Apache-2.0 OR MIT

package main

import (
	"context"

	"dagger/cairn/internal/dagger"
)

// basicSmoke is what smokeBasic has to know of a target.
type basicSmoke struct {
	// maxInstructions bounds the run.
	maxInstructions string
	// reset is why the second boot starts, as show system prints it.
	reset string
	// http is the version of HTTP that Redfish is served over.
	http string
}

// smokeBasic boots an image in femu from the reset to the console, gets an
// address by DHCP, makes an administrator, saves a hostname and restarts the BMC.
// The second boot has to read the hostname back, to know why it started and to
// serve Redfish to the outside. image has one flash image, *.pflash.
func smokeBasic(ctx context.Context, t buildTarget, image, femu *dagger.Directory) (string, error) {
	run := "femu --machine " + t.femuMachine + " --no-trace --max-instructions " + t.basicSmoke.maxInstructions +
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
			`saved: hostname=reboot\r`,
			smokeBoot + `=show system\r`,
			`#2, reset by ` + t.basicSmoke.reset + `=config get hostname\r`,
		}) + " /image/*.pflash > /tmp/femu.log 2>&1 &\n" +
		"http=" + t.basicSmoke.http + "\n" + smokeRedfish +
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
		WithDirectory("/image", image).
		WithExec([]string{"sh", "-c", run}).
		Stdout(ctx)
}
