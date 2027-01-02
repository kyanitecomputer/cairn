// Dagger CI module for Cairn — the Kyanite baseboard-management software stack.
//
// Builds use a single StageX image (reproducible, minimal). The Go runtime is
// cross-compiled with the TamaGo compiler (GOOS=tamago), installed in-container
// from the upstream tamago-go release. The ASPEED SoC/board support and the
// other Kyanite modules are fetched from public GitHub and wired up with an
// in-container go.work; every source directory defaults to its kyanitecomputer
// repository, so the whole flow builds from public sources with no local
// checkouts. Pass --<dir> to override any source for local development.
//
// Each firmware target (see targets) sets its own GOARCH/GOARM, build tags and
// link address; --target selects one, `ci` builds all of them.
//
// The AST2700 boots via its BootMCU (RISC-V RV32), which prepares DRAM and loads
// the CA35 payload. The `image` function builds that BootMCU firmware from the
// mcu-runtime Rust sources, builds the cairn CA35 payload, and stitches a
// complete SPI flash image with imgtools (in tools/imgtools) using the bmc-pb
// prebuilts (Caliptra, DDR training, DP FW) for the selected silicon revision.
//
// The Gigabyte MJ11-EC1 BMC (AST2500) boots fstart from the reset vector, which
// trains DRAM and enters cairn as its ELF payload. Its `image` builds fstart
// from fstart-io/fstart and assembles the whole CE0 flash with cairn inside.
//
// NOTE: the generated Dagger SDK glue (dagger.gen.go, internal/dagger) is not
// committed; run `dagger develop` once to regenerate it before invoking these
// functions.
//
// Usage (from the cairn repo root) — no arguments needed:
//
//	dagger call build export --path ./bin              # AST2700 CA35 payload ELF
//	dagger call build --target gigabyte-mj11-ec1-bmc export --path ./bin
//	dagger call test                                   # host unit tests
//	dagger call lint                                   # golangci-lint + commentcheck
//	dagger call ci                                     # build all targets + test + lint
//	dagger call image --bmc-pb ../bmc-pb --silicon a1 export --path ./out
//	dagger call image --target gigabyte-mj11-ec1-bmc export --path ./out
//	dagger call smoke                                  # boot the MJ11 image in femu
//	dagger call smoke --target ast2700-dcscm-evb       # the same for the AST2700,
//	dagger call smoke --target ocp-leopard-bmc         # for the AST2400
//	dagger call smoke --target asus-kommando           # and for the AST2600
//	dagger call sim --password env://CAIRN_SIM_ADMIN_PASSWORD up --ports 8443:8443
//	                                                   # the host simulator on https://localhost:8443
//
// Only the AST2700-A1 image needs --bmc-pb (the non-redistributable vendor
// prebuilts).
// The AST2700-A2 image (FLSH container + signed ATMN SoC manifest) is built by
// tools/a2/gen-a2-image.sh, not by this dagger function — the manifest signing
// uses the vendor cptra_imgtool and is not reproducible in-container.
package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"dagger/cairn/internal/dagger"
)

const (
	// StageX build images. pallet-cgo (Docker Hub) provides go + clang + lld +
	// llvm-*; the Rust image supplies the BootMCU cross toolchain.
	stagexPallet = "stagex/pallet-cgo:sx2026.06.0"
	stagexRust   = "stagex/pallet-rust:sx2026.06.0"

	roAlign = "0x1000"

	defaultTarget = "ast2700-dcscm-evb"

	// BootMCU (RISC-V RV32) firmware, built from the mcu-runtime Rust
	// sources. These match mcu-runtime's own build parameters.
	bootmcuTarget = "riscv32imc-unknown-none-elf"
	bootmcuBin    = "rot_ast2700_bootmcu"
	// No portable_atomic_unsafe_assume_single_core cfg: app-rot deliberately
	// uses portable-atomic's critical-section provider (riscv
	// critical-section-single-hart), which is mutually exclusive with that cfg.
	bootmcuFlags = "-C link-arg=-Tmemory.x -C link-arg=-Tlink.x -C link-arg=--nmagic"

	// Public source defaults. When a source directory is not passed explicitly,
	// it is fetched from the kyanitecomputer GitHub org so the whole flow builds
	// from public sources with no local checkouts. Override any --<dir> for
	// local development.
	orgGit        = "https://github.com/kyanitecomputer/"
	branchMain    = "main"
	tamagoRef     = "aspeed-next" // tamago fork branch carrying the ASPEED SoCs and boards
	redfishRef    = "main"
	aspeedGoRef   = branchMain
	natsServerRef = "fs-interface" // nats-server fork branch (custom storage provider)
	lnetoRepo     = "https://github.com/soypat/lneto"
	lnetoRef      = "4a1a0a057bc1e1aaed0e6cfda713387609cc3196" // upstream main

	// The TamaGo compiler is installed from the upstream release (no fork). The
	// linux-amd64 tarball unpacks to /usr/local/tamago-go with the go binary at
	// /usr/local/tamago-go/bin/go.
	tamagoGoURL = "https://github.com/usbarmory/tamago-go/releases/download/tamago-go1.27.5/tamago-go1.27.5.linux-amd64.tar.gz"
	tamagoGoBin = "/usr/local/tamago-go/bin"

	// facet, the web UI, changes when a commit here says so. It is built with a
	// Node.js and a pnpm that have been out for two weeks, as its dependencies
	// have to be; pnpmVersion is the one of its package.json.
	facetRef     = "21b461bd08d6bd90e59c35459febb2a6ef54fce5"
	nodeImage    = "docker.io/library/node:26.15.0-trixie@sha256:dbb2466ce9312874d6fb2e7424c0b85a11ba3da17d1c322d0760c78c47d031ff"
	pnpmVersion  = "11.3.0"
	pnpmChecksum = "sha256:5ade1ef51cf36441f4a00931eaf9003654689eba3684939f70d7576b2dfb8474"

	// golangci-lint is built from source with the container's Go. Its
	// configuration and the commentcheck source checker come from
	// kyanitecomputer/.github at orgRev, which is also what the Go workflow of
	// the other repositories is pinned to.
	golangciLintVersion = "v2.16.0"
	orgRepo             = "https://github.com/kyanitecomputer/.github"
	orgRev              = "e750e9ffcf402fa691df0c1784189c4573c29d61"

	// fstart, the boot firmware of the targets up to the AST2600. rustup installs the
	// nightly its rust-toolchain.toml pins. SOURCE_DATE_EPOCH matches fstart's
	// own CI so images are comparable.
	fstartGit       = "https://github.com/fstart-io/fstart"
	fstartRef       = "master"
	fstartImage     = "docker.io/library/rust:slim-trixie"
	sourceDateEpoch = "1735689600"

	// femu, the emulator the smoke test boots the images in.
	femuGit = "https://github.com/ArthurHeymans/femu"
	femuRef = "c0230277cf9fd662c7c22eccaa5ddd52ae5f8cf8" // main
	// femuMaxInstructions bounds the smoke run, which boots twice. Unpacking
	// the payload takes about 1G instructions each time, the certificates of
	// an administrator's first login another 1G.
	femuMaxInstructions = "12000000000"
	// smokeBanner is cairn's first banner line.
	smokeBanner = "Cairn Baseboard Management Controller"
	// smokeSharedSaved is what the shared run ends on: the interface that was
	// saved before the reboot, which the second boot reads back from the flash.
	smokeSharedSaved = "shared               (saved)"
	// smokeFault is what the log says when the supervisor contained the panic
	// of fault panic-child in the lab image.
	smokeFault = `panicked: injected fault`
	// faultMaxInstructions bounds the runs that inject faults: the one of
	// faultSteps boots six times.
	faultMaxInstructions = "30000000000"
	// smokeLease is what show net prints once femu's DHCP server (10.0.2.2
	// leases 10.0.2.15/24) answered, and smokePing what net ping prints when
	// that server answered all three echo requests.
	smokeLease = "Address:   10.0.2.15/24 (dhcp"
	smokePing  = "3 sent, 3 received"
	// smokeSensor is the last line of show sensors.
	smokeSensor = "CPU_FAN  "
	// smokeFanHeld is what the log says once the host has run for a while, and
	// smokeFan what show fans prints then.
	smokeFanHeld = "not driven by this firmware rpm"
	smokeFan     = "full speed (not driven by this firmware), the curve asks for"
	// smokeFanDuty is the control register of the PWM after fan duty, and
	// smokeFanAuto what the log says once the loop has the fan.
	smokeFanDuty = "PTCR00 0x00010101"
	smokeFanAuto = "fan follows its curve"
	// smokeNCSI is what ncsi prints once its manager enabled the channel, and
	// smokeNCSILink what show net prints for the shared port then.
	smokeNCSI     = "State:     active, package 0 channel 0"
	smokeNCSILink = "Shared:    up, 1000 Mbit/s full duplex on NC-SI package 0 channel 0"
	// smokePower is what power status prints: the host of femu is off.
	smokePower = "host power: off"
	// smokePowerOn is what power on prints once the host has started.
	smokePowerOn = "(power on by console)"
	// smokePowerCycle is what the log says once the host is back.
	smokePowerCycle = "power cycle: power cycle by console"
	// smokeIdentify is what identify on prints once the LED is lit.
	smokeIdentify = "location LED: on"
	// smokePanel is what the log says when Cairn took the buttons of the front
	// panel over, ten seconds after it is up.
	smokePanel = "the BMC handles the buttons of the front panel"
	// smokeSharedMAC is the address of MAC1 in the synthetic SKU image
	// (skutest.SharedMAC), which the shared image's stack uses.
	smokeSharedMAC = "02:4b:59:00:00:02 (MAC1, RMII, NC-SI)"
	// smokeSaved is what config get prints on the second boot of the dedicated
	// run for the hostname that was saved to the flash store before the reboot.
	smokeSaved = "smoke                (saved)"
	// smokeNoAdmin is what user list prints while no administrator exists,
	// and the HTTPS service therefore listens for nothing.
	smokeNoAdmin = "Network management: waiting for an administrator account"
	// smokeOptOut is the log line of redfish off, while the web UI is off as it
	// is from the factory, closing the listener, and
	// smokeDisabled what user list prints when an administrator exists, the
	// network has an address and Redfish is opted out: the service stays
	// closed.
	smokeOptOut   = "disabled, closing the listener"
	smokeDisabled = "Network management: disabled by configuration"
	// smokeServing is the log line of the HTTPS listener coming up, and
	// smokeListening what user list prints from then on.
	smokeServing   = "serving HTTPS"
	smokeListening = "Network management: listening"
	// smokeRedirect is the log line of port 80 coming up, with the web UI.
	smokeRedirect = "serving plain HTTP"
	// smokeBridges is the log line of each boot that closed the host's ways
	// into the BMC and read the registers back.
	smokeBridges = "host bridges closed"
	// smokeCertsKept is the log line of the second boot that finds the
	// certificates of the first in the store.
	smokeCertsKept = "TLS certificates loaded from the store"

	// The Redfish validators run in a Python image: the ones redfish pins in
	// scripts/validators.txt, with the OCP Baseline Hardware Management profile
	// at a fixed commit of the OCP repository, and the OCP Server profile for
	// the report of what a server BMC would still need.
	validatorImage   = "docker.io/library/python:3.13-slim-trixie"
	ocpProfilesGit   = "https://github.com/opencomputeproject/HWMgmt-OCP-Profiles"
	ocpProfilesRef   = "ed8ad669df0c28106ec55c43f3a01abf8f6da29c"
	ocpProfile       = "OCPBaselineHardwareManagement.v1_1_1.json"
	ocpServerProfile = "OCPServerHardwareManagement.v1_0_0.json"
	// The Server profile requires the Baseline profile in at least 1.0.1.
	ocpBaseline101 = "OCPBaselineHardwareManagement.v1_0_1.json"
	// redfishPassword is the password of the administrator the validators log
	// in with, on the host simulator and on the emulated BMC alike.
	redfishPassword = "correct horse battery"

	// simPort is the port the host simulator serves HTTPS on in its container.
	simPort = 8443
)

// buildTarget is one cairn firmware target: the main package and how the
// TamaGo compiler builds it.
type buildTarget struct {
	pkg string
	// platform is the package of its chip, to lint with it.
	platform string
	goarch   string
	goarm    string
	tags     string
	// lab says that the target has fault injection for the lab tag, so that ci
	// builds and lints both variants.
	lab bool
	// hostBridges says that the target closes the host's ways into it, unless
	// openBridgesTag is set.
	hostBridges bool
	// fansHeld says that driving the fans was not tried on the board yet, so that
	// only the lab image may have the code for it.
	fansHeld bool
	// text is the link address of the text segment (-T).
	text string
	// fstartBoard names the fstart board that boots this target, if any.
	fstartBoard string
	// fstartCommit is the fstart that has the board, until fstartRef has it.
	fstartCommit string
	// femuMachine names the femu machine that boots this target's image, if any.
	femuMachine string
	// basicSmoke says how smokeBasic tests this target. Without it, the target
	// gets the long test of the MJ11.
	basicSmoke *basicSmoke
}

// targets lists every firmware target; targetNames fixes their order.
var targets = map[string]buildTarget{
	// CA35-view DRAM text base. The payload links 64 MB into DRAM
	// (RamStart 0x400000000 + 0x4000000), leaving ~960 MB of heap between the
	// binary end and the stack — the layout proven by the cmd/nats validation.
	// linkcpuinit brings up the CA35 secondary-init path.
	"ast2700-dcscm-evb": {
		pkg:      "./target/ast2700-dcscm-evb",
		platform: "./platform/ast2700",
		goarch:   "arm64",
		tags:     "linkcpuinit,ast2700dcscm",
		text:     "0x404000000",

		femuMachine: "ast2700",
		// The first boot takes 26G, nearly all of them waiting for the flash to
		// be erased for the store.
		basicSmoke: &basicSmoke{maxInstructions: "50000000000", reset: "software (wdt0)", http: "2"},
	},
	// The ARM1176JZ-S is ARMv6 and has no VFP unit.
	"gigabyte-mj11-ec1-bmc": {
		pkg:         "./target/gigabyte-mj11-ec1-bmc",
		platform:    "./platform/ast2500",
		lab:         true,
		hostBridges: true,
		fansHeld:    true,
		goarch:      "arm",
		goarm:       "6,softfloat",
		// nethttpomithttp2 leaves HTTP/2 out of net/http: Redfish clients
		// speak HTTP/1.1, and the bundle is 0.35 MiB of the image.
		tags:        "nethttpomithttp2," + facetTag,
		text:        "0x80010000",
		fstartBoard: "gigabyte-mj11-ec1-bmc",
		femuMachine: "ast2500",
	},
	// linkcpuinit takes the start code of the board, which turns on the MMU
	// before the runtime needs it.
	"asus-kommando": {
		pkg:          "./target/asus-kommando",
		platform:     "./platform/ast2600",
		goarch:       "arm",
		goarm:        "7,softfloat",
		tags:         "linkcpuinit,nethttpomithttp2",
		text:         "0x80010000",
		fstartBoard:  "asus-kommando",
		fstartCommit: "a7e7a91eacfaf0de57da74d044783deb06a35a2e",
		femuMachine:  "kommando",
		basicSmoke:   &basicSmoke{maxInstructions: "80000000000", reset: "software (wdt1)", http: "1.1"},
	},
	// The ARM926EJ-S is ARMv5.
	"ocp-leopard-bmc": {
		pkg:         "./target/ocp-leopard-bmc",
		platform:    "./platform/ast2400",
		goarch:      "arm",
		goarm:       "5",
		tags:        "nethttpomithttp2",
		text:        "0x40010000",
		fstartBoard: "ocp-leopard-bmc",
		femuMachine: "ast2400",
		basicSmoke:  &basicSmoke{maxInstructions: "40000000000", reset: "software (wdt)", http: "1.1"},
	},
}

var targetNames = []string{"ast2700-dcscm-evb", "asus-kommando", "gigabyte-mj11-ec1-bmc", "ocp-leopard-bmc"}

func lookupTarget(name string) (buildTarget, error) {
	if name == "" {
		name = defaultTarget
	}
	t, ok := targets[name]
	if !ok {
		return buildTarget{}, fmt.Errorf("unknown target %q (want one of %v)", name, targetNames)
	}
	return t, nil
}

// orRepo returns dir when supplied, otherwise the tree of a kyanitecomputer
// repository branch — the default that lets builds run from public sources.
func orRepo(dir *dagger.Directory, repo, ref string) *dagger.Directory {
	if dir != nil {
		return dir
	}
	return dag.Git(orgGit + repo).Branch(ref).Tree()
}

// pinned resolves a branch to its current commit and returns that commit's
// tree, so the tree and the recorded revision always match.
func pinned(ctx context.Context, url, ref string) (*dagger.Directory, string, error) {
	commit, err := dag.Git(url).Branch(ref).Commit(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("resolve %s %s: %w", url, ref, err)
	}
	return dag.Git(url).Commit(commit).Tree(), commit, nil
}

const buildinfoPkg = "src.kyanite.computer/cairn/pkg/buildinfo"

// srcRevision records the commit of one source; symbol names its variable in
// pkg/buildinfo.
type srcRevision struct {
	name, symbol, commit string
}

// sources are the trees a cairn build compiles, with their revisions. A
// source passed on the command line reads "local".
type sources struct {
	src, tamago, core, scree, natsServer, aspeedGo, lneto, schema, dmtf, redfish *dagger.Directory
	revisions                                                                    []srcRevision

	// facet is the web UI and facetSchema the schema it is built with, which
	// facet chooses. Only some builds have it, so its revision is not in
	// revisions.
	facet, facetSchema *dagger.Directory
	facetRevision      srcRevision
}

// resolveSources fills every source not supplied by the caller from public
// GitHub, pinned to a commit. revision is cairn's own, when known.
func resolveSources(ctx context.Context, revision string, src, tamago, core, scree, natsServer, aspeedGo, lneto, schema, dmtf, redfish, facet *dagger.Directory) (*sources, error) {
	if revision == "" {
		revision = "local"
	}
	s := &sources{src: src, revisions: []srcRevision{{"cairn", "cairnRev", revision}}}
	for _, d := range []struct {
		name, symbol, url, ref string
		dir                    *dagger.Directory
		out                    **dagger.Directory
	}{
		{"core", "coreRev", orgGit + "core", branchMain, core, &s.core},
		{"tamago", "tamagoRev", orgGit + "tamago", tamagoRef, tamago, &s.tamago},
		{"aspeed-go", "aspeedGoRev", orgGit + "aspeed-go", aspeedGoRef, aspeedGo, &s.aspeedGo},
		{"lneto", "lnetoRev", "", "", lneto, &s.lneto},
		{"scree", "screeRev", orgGit + "scree", branchMain, scree, &s.scree},
		{"schema", "schemaRev", orgGit + "schema", branchMain, schema, &s.schema},
		{"dmtf", "dmtfRev", orgGit + "dmtf", branchMain, dmtf, &s.dmtf},
		{"redfish", "redfishRev", orgGit + "redfish", redfishRef, redfish, &s.redfish},
		{"nats-server", "natsServerRev", orgGit + "nats-server", natsServerRef, natsServer, &s.natsServer},
	} {
		rev := "local"
		switch {
		case d.dir != nil:
			*d.out = d.dir
		case d.name == "lneto":
			*d.out = dag.Git(lnetoRepo).Commit(lnetoRef).Tree()
			rev = lnetoRef
		default:
			tree, commit, err := pinned(ctx, d.url, d.ref)
			if err != nil {
				return nil, err
			}
			*d.out, rev = tree, commit
		}
		s.revisions = append(s.revisions, srcRevision{d.name, d.symbol, rev})
	}
	s.facet, s.facetRevision = facet, srcRevision{"facet", "facetRev", "local"}
	if facet == nil {
		s.facet = dag.Git(orgGit + "facet").Commit(facetRef).Tree()
		s.facetRevision.commit = facetRef
	}
	commit, err := s.facet.File("schema-commit").Contents(ctx)
	if err != nil {
		return nil, fmt.Errorf("schema commit of facet: %w", err)
	}
	s.facetSchema = dag.Git(orgGit + "schema").Commit(strings.TrimSpace(commit)).Tree()
	return s, nil
}

// built returns the revisions of what a build with tags is made from.
func (s *sources) built(tags string) []srcRevision {
	if !hasFacet(tags) {
		return s.revisions
	}
	return append(slices.Clone(s.revisions), s.facetRevision)
}

// xflags returns the linker flags that record the revisions of a build with
// tags in pkg/buildinfo.
func (s *sources) xflags(tags string) string {
	var b strings.Builder
	for _, r := range s.built(tags) {
		fmt.Fprintf(&b, " -X %s.%s=%s", buildinfoPkg, r.symbol, r.commit)
	}
	return b.String()
}

// revisionsFile lists the revisions of a build with tags, one "name commit" pair
// per line.
func (s *sources) revisionsFile(tags string, extra ...srcRevision) string {
	var b strings.Builder
	for _, r := range append(slices.Clone(s.built(tags)), extra...) {
		fmt.Fprintf(&b, "%s %s\n", r.name, r.commit)
	}
	return b.String()
}

// Cairn is the Dagger module root.
type Cairn struct{}

// base composes the StageX build container with the tamago-go compiler, the
// ASPEED tamago fork, and the shared core module wired up through an
// in-container go.work. The tamago-go binary is placed first on PATH so `go`
// resolves to the TamaGo compiler.
func (m *Cairn) base(s *sources) *dagger.Container {
	goCache := dag.CacheVolume("cairn-go-mod")
	goBuild := dag.CacheVolume("cairn-go-build")

	// In-container workspace: cairn + the shared core module + the tamago fork
	// (AST2700 support) + scree + nats-server + aspeed-go (FTGMAC/SPI HAL) +
	// lneto (userspace TCP/IP) + dmtf (NC-SI) + redfish (the Redfish library) +
	// schema/gen/go (generated protobuf module, vanity import
	// src.kyanite.computer/schema/gen/go).
	goWork := "go 1.27.2\n\nuse (\n\t./cairn\n\t./core\n\t./tamago\n\t./scree\n\t./nats-server\n\t./aspeed-go\n\t./lneto\n\t./redfish\n\t./schema/gen/go\n\t./dmtf\n)\n"

	return dag.Container().
		From(stagexPallet).
		WithMountedCache("/go/pkg/mod", goCache).
		WithMountedCache("/root/.cache/go-build", goBuild).
		// Install the TamaGo compiler from the upstream release tarball
		// (unpacks to /usr/local/tamago-go).
		WithMountedFile("/tmp/tamago-go.tar.gz", dag.HTTP(tamagoGoURL)).
		WithExec([]string{"tar", "-xzf", "/tmp/tamago-go.tar.gz", "-C", "/"}).
		WithDirectory("/build/cairn", s.src).
		WithDirectory("/build/core", s.core).
		WithDirectory("/build/tamago", s.tamago).
		WithDirectory("/build/scree", s.scree).
		WithDirectory("/build/nats-server", s.natsServer).
		WithDirectory("/build/aspeed-go", s.aspeedGo).
		WithDirectory("/build/lneto", s.lneto).
		WithDirectory("/build/schema", s.schema).
		WithDirectory("/build/dmtf", s.dmtf).
		WithDirectory("/build/redfish", s.redfish).
		WithNewFile("/build/go.work", goWork).
		WithEnvVariable("GOWORK", "/build/go.work").
		WithEnvVariable("GOTOOLCHAIN", "local").
		WithEnvVariable("GOOS", "tamago").
		WithEnvVariable("GOARCH", "arm64").
		WithEnvVariable("GOOSPKG", "github.com/usbarmory/tamago").
		WithEnvVariable("PATH", tamagoGoBin+":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin").
		// scree's JetStream adapter is its own module on newer scree.
		WithWorkdir("/build").
		WithExec([]string{"sh", "-c", "if [ -f scree/jetstream/go.mod ]; then go work use ./scree/jetstream; fi"}).
		WithWorkdir("/build/cairn")
}

// labTag is the build tag of the fault injection, which does not belong in a
// production image.
const labTag = "lab"

// fanDriver is the function without which no image takes a PWM pin.
const fanDriver = "pwmtach.Drive"

// openBridgesTag is the build tag that leaves the host its ways into the BMC.
const openBridgesTag = "openbridges"

// withLab returns the build tags of an image: tags, or the target's, plus the
// lab tag if lab is set. It returns "" when there is nothing to override.
func withLab(t buildTarget, tags string, lab bool) string {
	if !lab {
		return tags
	}
	return addTag(t, tags, labTag)
}

// commaTags returns tags separated by commas. Go also accepts spaces, but not
// both, and what looks for a tag here or adds one expects commas.
func commaTags(tags string) string {
	return strings.Join(strings.FieldsFunc(tags, func(r rune) bool { return r == ',' || r == ' ' }), ",")
}

// addTag returns tags, or the target's, plus tag.
func addTag(t buildTarget, tags, tag string) string {
	if tags == "" {
		tags = t.tags
	}
	if tags == "" {
		return tag
	}
	return tags + "," + tag
}

// withELF cross-compiles target t into out, recording the revisions of s.
// tags overrides the target's build tags when set.
func withELF(ctr *dagger.Container, s *sources, t buildTarget, tags, out string) *dagger.Container {
	if tags == "" {
		tags = t.tags
	}
	return withFacet(ctr, s, tags).
		WithEnvVariable("GOARCH", t.goarch).
		WithEnvVariable("GOARM", t.goarm).
		WithExec([]string{"mkdir", "-p", "/out"}).
		WithExec([]string{
			"go", "build", "-trimpath",
			"-tags", tags,
			"-ldflags", "-T " + t.text + " -R " + roAlign + s.xflags(tags),
			"-o", out,
			t.pkg,
		})
}

// elf cross-compiles target t into /out/cairn.elf.
func (m *Cairn) elf(t buildTarget, s *sources, lab bool) *dagger.Container {
	return withELF(m.base(s), s, t, withLab(t, "", lab), "/out/cairn.elf")
}

// Build cross-compiles the ELF of one target and returns it.
func (m *Cairn) Build(
	ctx context.Context,
	// +defaultPath="."
	src *dagger.Directory,
	// +default="ast2700-dcscm-evb"
	target string,
	// cairn's revision, recorded in the image ("local" when unset).
	// +optional
	revision string,
	// +optional
	tamago *dagger.Directory,
	// +optional
	core *dagger.Directory,
	// +optional
	scree *dagger.Directory,
	// +optional
	natsServer *dagger.Directory,
	// +optional
	aspeedGo *dagger.Directory,
	// +optional
	lneto *dagger.Directory,
	// +optional
	schema *dagger.Directory,
	// +optional
	dmtf *dagger.Directory,
	// +optional
	redfish *dagger.Directory,
	// +optional
	facet *dagger.Directory,
	// lab builds the fault injection in.
	// +optional
	lab bool,
) (*dagger.File, error) {
	t, err := lookupTarget(target)
	if err != nil {
		return nil, err
	}
	s, err := resolveSources(ctx, revision, src, tamago, core, scree, natsServer, aspeedGo, lneto, schema, dmtf, redfish, facet)
	if err != nil {
		return nil, err
	}
	return m.elf(t, s, lab).File("/out/cairn.elf"), nil
}

// Test runs the host unit tests (Linux userspace, user_linux build tag).
func (m *Cairn) Test(
	ctx context.Context,
	// +defaultPath="."
	src *dagger.Directory,
	// +optional
	tamago *dagger.Directory,
	// +optional
	core *dagger.Directory,
	// +optional
	scree *dagger.Directory,
	// +optional
	natsServer *dagger.Directory,
	// +optional
	aspeedGo *dagger.Directory,
	// +optional
	lneto *dagger.Directory,
	// +optional
	schema *dagger.Directory,
	// +optional
	dmtf *dagger.Directory,
	// +optional
	redfish *dagger.Directory,
	// +optional
	facet *dagger.Directory,
) (string, error) {
	s, err := resolveSources(ctx, "", src, tamago, core, scree, natsServer, aspeedGo, lneto, schema, dmtf, redfish, facet)
	if err != nil {
		return "", err
	}
	return withFacet(m.base(s), s, facetTag).
		WithEnvVariable("GOOS", "linux").
		WithEnvVariable("GOARCH", "amd64").
		WithoutEnvVariable("GOARM").
		WithExec([]string{"go", "test", "-tags", "user_linux", "./..."}).
		WithExec([]string{"go", "test", "-tags", "user_linux,nethttpomithttp2," + facetTag, "./pkg/facetui/", "./target/sim/"}).
		// The MJ11 image leaves HTTP/2 out, and what its listener offers
		// depends on that.
		WithExec([]string{"go", "test", "-tags", "user_linux,nethttpomithttp2", "./pkg/redfishbmc/", "./pkg/redfishunit/", "./target/sim/"}).
		// imgtools is a module of its own.
		WithEnvVariable("GOWORK", "off").
		WithExec([]string{"go", "test", "-C", "tools/imgtools", "./..."}).
		Stdout(ctx)
}

// Lint runs golangci-lint with the organization's shared configuration, and
// commentcheck. golangci-lint analyzes the host build (user_linux tag), the
// GOOS=tamago build of every target, which sees the files the host build
// leaves out, the simulator without HTTP/2, and tools/imgtools, a module of its
// own.
func (m *Cairn) Lint(
	ctx context.Context,
	// +defaultPath="."
	src *dagger.Directory,
	// +optional
	tamago *dagger.Directory,
	// +optional
	core *dagger.Directory,
	// +optional
	scree *dagger.Directory,
	// +optional
	natsServer *dagger.Directory,
	// +optional
	aspeedGo *dagger.Directory,
	// +optional
	lneto *dagger.Directory,
	// +optional
	schema *dagger.Directory,
	// +optional
	dmtf *dagger.Directory,
	// +optional
	redfish *dagger.Directory,
	// +optional
	facet *dagger.Directory,
) (string, error) {
	s, err := resolveSources(ctx, "", src, tamago, core, scree, natsServer, aspeedGo, lneto, schema, dmtf, redfish, facet)
	if err != nil {
		return "", err
	}
	return m.lint(ctx, s)
}

// lintTools adds golangci-lint and commentcheck to ctr. golangci-lint must be
// built with a Go at least as new as the code it analyzes, which the
// TamaGo compiler is.
func lintTools(ctr *dagger.Container) *dagger.Container {
	install := "GOWORK=off GOOS=linux GOARCH=amd64 GOBIN=/usr/local/bin go install "
	return ctr.
		WithMountedCache("/root/.cache/golangci-lint", dag.CacheVolume("cairn-golangci-lint")).
		WithDirectory("/org", dag.Git(orgRepo).Commit(orgRev).Tree()).
		WithWorkdir("/tmp").
		WithExec([]string{"sh", "-c", install + "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@" + golangciLintVersion}).
		WithWorkdir("/org/tools").
		WithExec([]string{"sh", "-c", install + "./cmd/commentcheck"}).
		WithWorkdir("/build/cairn")
}

func (m *Cairn) lint(ctx context.Context, s *sources) (string, error) {
	const config = "/org/golangci.yml"
	ctr := lintTools(m.base(s))

	host := ctr.
		WithEnvVariable("GOOS", "linux").
		WithEnvVariable("GOARCH", "amd64").
		WithoutEnvVariable("GOARM").
		WithExec([]string{"golangci-lint", "run", "--build-tags", "user_linux", "--config", config, "./..."})
	if _, err := host.Sync(ctx); err != nil {
		return "", fmt.Errorf("golangci-lint (host): %w", err)
	}
	out := "golangci-lint host: ok\n"

	// A target's packages and the shared ones; the other targets' packages do
	// not build with this target's tags.
	for _, name := range targetNames {
		t := targets[name]
		variants := []string{t.tags}
		if t.lab {
			variants = append(variants, withLab(t, "", true))
		}
		if t.hostBridges {
			variants = append(variants, addTag(t, "", openBridgesTag))
		}
		for _, tags := range variants {
			args := []string{"golangci-lint", "run", "--build-tags", tags, "--config", config, ".", "./pkg/...", t.platform + "/...", t.pkg + "/..."}
			_, err := withFacet(ctr, s, tags).
				WithEnvVariable("GOARCH", t.goarch).
				WithEnvVariable("GOARM", t.goarm).
				WithExec(args).
				Sync(ctx)
			if err != nil {
				return "", fmt.Errorf("golangci-lint (%s %s): %w", name, tags, err)
			}
			out += "golangci-lint " + name + " " + tags + ": ok\n"
		}
	}

	// The simulator is built without HTTP/2 too, and has files for that.
	simTags := host.
		WithExec([]string{"golangci-lint", "run", "--build-tags", "user_linux,nethttpomithttp2", "--config", config, "./target/sim/..."})
	if _, err := simTags.Sync(ctx); err != nil {
		return "", fmt.Errorf("golangci-lint (sim without HTTP/2): %w", err)
	}
	out += "golangci-lint sim without HTTP/2: ok\n"

	facetTags := withFacet(host, s, facetTag).
		WithExec([]string{"golangci-lint", "run", "--build-tags", "user_linux," + facetTag, "--config", config, "./pkg/facetui/...", "./target/sim/..."})
	if _, err := facetTags.Sync(ctx); err != nil {
		return "", fmt.Errorf("golangci-lint (with facet): %w", err)
	}
	out += "golangci-lint with facet: ok\n"

	imgtools := ctr.
		WithWorkdir("/build/cairn/tools/imgtools").
		WithEnvVariable("GOWORK", "off").
		WithEnvVariable("GOOS", "linux").
		WithEnvVariable("GOARCH", "amd64").
		WithoutEnvVariable("GOARM")
	if _, err := imgtools.WithExec([]string{"golangci-lint", "run", "--config", config, "./..."}).Sync(ctx); err != nil {
		return "", fmt.Errorf("golangci-lint (tools/imgtools): %w", err)
	}
	out += "golangci-lint tools/imgtools: ok\n"

	if _, err := ctr.WithExec([]string{"commentcheck", "./..."}).Sync(ctx); err != nil {
		return "", fmt.Errorf("commentcheck: %w", err)
	}
	return out + "commentcheck: ok", nil
}

// imgtools builds the tool that stitches images, for linux/amd64 and
// static, so that it runs in any of the containers.
func (m *Cairn) imgtools(s *sources) *dagger.File {
	return m.base(s).
		WithEnvVariable("GOWORK", "off").
		WithEnvVariable("GOOS", "linux").
		WithEnvVariable("GOARCH", "amd64").
		WithEnvVariable("CGO_ENABLED", "0").
		WithExec([]string{"go", "build", "-C", "/build/cairn/tools/imgtools", "-o", "/out/imgtools", "."}).
		File("/out/imgtools")
}

// imageContainer composes the cairn payload build (Go/TamaGo) with the imgtools
// stitcher and the bmc-pb prebuilts — everything needed to stitch an AST2700 SPI
// flash image except the BootMCU firmware, which is either provided as a
// prebuilt (see Image's bootMcuFmc) or built from Rust by bootMCU below.
func (m *Cairn) imageContainer(s *sources, bmcPb *dagger.Directory) *dagger.Container {
	return m.base(s).
		WithDirectory("/build/bmc-pb", bmcPb).
		WithExec([]string{"mkdir", "-p", "/out"}).
		WithFile("/usr/local/bin/imgtools", m.imgtools(s))
}

// bootMCUFirmwareELF builds the BootMCU firmware ELF from the mcu-runtime
// Rust sources in the StageX Rust image (pinned/overridable via rustImage).
// StageX ships a rustup-less toolchain with no prebuilt riscv32 std, so core is
// built via -Zbuild-std (RUSTC_BOOTSTRAP unlocks it on the pinned stable
// toolchain) — the same approach mcu-runtime's own CI uses.
func (m *Cairn) bootMCUFirmwareELF(
	rustImage string,
	mcuRuntime, aspeedRs, aspeedData *dagger.Directory,
) *dagger.File {
	elf := "/build/mcu-runtime/app-rot/target/" +
		bootmcuTarget + "/release/" + bootmcuBin
	return dag.Container().
		From(rustImage).
		WithEnvVariable("CARGO_HOME", "/usr/local/cargo").
		WithEnvVariable("RUSTC_BOOTSTRAP", "1").
		WithDirectory("/build/mcu-runtime", mcuRuntime).
		WithDirectory("/build/aspeed-rs", aspeedRs).
		WithDirectory("/build/aspeed-data", aspeedData).
		WithWorkdir("/build/mcu-runtime/app-rot").
		WithEnvVariable("RUSTFLAGS", bootmcuFlags).
		WithExec([]string{"cargo", "build",
			"--target", bootmcuTarget,
			"--release",
			"--bin", bootmcuBin,
			"--no-default-features",
			"--features", "ast2700-bootmcu",
			"-Z", "build-std=core",
		}).
		File(elf)
}

// bootMCU copies the separately-built BootMCU firmware ELF into the image
// container and objcopies it to the raw FMC binary at
// /out/rot_ast2700_bootmcu.fmc.bin. llvm-objcopy comes from the pallet-cgo base.
func (m *Cairn) bootMCU(ctr *dagger.Container, firmware *dagger.File) *dagger.Container {
	return ctr.
		WithFile("/out/rot_ast2700_bootmcu.elf", firmware).
		WithExec([]string{"llvm-objcopy", "-O", "binary",
			"/out/rot_ast2700_bootmcu.elf",
			"/out/rot_ast2700_bootmcu.fmc.bin"}).
		WithWorkdir("/build/cairn")
}

// fstartImage builds fstart for board and assembles its whole CE0 flash image
// with payload as the ELF payload, into /out. The image is signed with an
// ephemeral key, which suits development images only.
//
// No cache volume holds the target directory: builds that share one at the same
// time take each other's image. The layer of the compiled stages does not depend
// on the payload, so it is what saves the time.
func (m *Cairn) fstartImage(fstart *dagger.Directory, board string, payload *dagger.File) *dagger.Container {
	return dag.Container().
		From(fstartImage).
		// Install the pinned toolchain before the sources go in, so the layer
		// survives fstart changes.
		WithFile("/build/fstart/rust-toolchain.toml", fstart.File("rust-toolchain.toml")).
		WithWorkdir("/build/fstart").
		WithExec([]string{"rustup", "toolchain", "install"}).
		// A local checkout may bring images of its own.
		WithDirectory("/build/fstart", fstart.WithoutDirectory("target")).
		WithEnvVariable("SOURCE_DATE_EPOCH", sourceDateEpoch).
		WithExec([]string{"cargo", "fbuild", "build",
			"--board", board, "--release", "--payload", "elf"}).
		WithFile("/build/payload.elf", payload).
		WithExec([]string{"cargo", "fbuild", "assemble",
			"--board", board, "--release",
			"--payload", "elf", "--kernel", "/build/payload.elf"}).
		// The image lands under two hashed directories.
		WithExec([]string{"sh", "-c", `set -- target/fstart-build/` + board + `/release/*/image/*/*.pflash
[ $# = 1 ] && [ -f "$1" ] || { echo "want one image, have: $*" >&2; exit 1; }
mkdir -p /out && cp "$1" /out/`})
}

// fstartOut builds the image of an fstart-booted target: the flash image,
// cairn.elf, REVISIONS, SHA256SUMS and, if it has the web UI, the SBOM of that.
func (m *Cairn) fstartOut(ctx context.Context, s *sources, t buildTarget, buildTags string, fstart *dagger.Directory) (*dagger.Directory, error) {
	fstartRev := "local"
	if fstart == nil {
		if t.fstartCommit != "" {
			fstart, fstartRev = dag.Git(fstartGit).Commit(t.fstartCommit).Tree(), t.fstartCommit
		} else {
			var err error
			if fstart, fstartRev, err = pinned(ctx, fstartGit, fstartRef); err != nil {
				return nil, err
			}
		}
	}
	payload := withELF(m.base(s), s, t, buildTags, "/out/cairn.elf").
		File("/out/cairn.elf")
	if buildTags == "" {
		buildTags = t.tags
	}
	image := m.fstartImage(fstart, t.fstartBoard, payload)
	if hasFacet(buildTags) {
		image = image.WithFile("/out/"+facetSBOM, facetBuild(s).File("/out/"+facetSBOM))
	}
	return image.
		WithFile("/out/cairn.elf", payload).
		WithNewFile("/out/REVISIONS", s.revisionsFile(buildTags, srcRevision{name: "fstart", commit: fstartRev})).
		WithWorkdir("/out").
		WithExec([]string{"sh", "-c", markOpenBridges(t, buildTags)}).
		WithExec([]string{"sh", "-c", "sha256sum * > SHA256SUMS"}).
		Directory("/out"), nil
}

// markOpenBridges returns the shell commands that tell the files of an image
// that leaves the bridges open from those of every other: by their names, and
// by the revision of cairn, as the running image reports it.
func markOpenBridges(t buildTarget, buildTags string) string {
	if !t.hostBridges || !slices.Contains(strings.Split(buildTags, ","), openBridgesTag) {
		return "true"
	}
	return `set -e
for f in cairn.elf *.pflash; do mv "$f" "${f%.*}-` + openBridgesTag + `.${f##*.}"; done
sed -i '/^cairn /s/$/+` + openBridgesTag + `/' REVISIONS`
}

// femuBinary builds femu from src.
func femuBinary(src *dagger.Directory) *dagger.File {
	return dag.Container().
		From(fstartImage).
		WithDirectory("/build/femu", src).
		WithWorkdir("/build/femu").
		WithExec([]string{"cargo", "build", "--locked", "--release", "-p", "femu"}).
		File("target/release/femu")
}

// Image builds a complete SPI flash image for a target.
//
// For the AST2700 DC-SCM EVB it builds the cairn CA35 payload (TamaGo) and
// stitches it, the BootMCU firmware, and the bmc-pb prebuilts (Caliptra, DDR
// training, DP FW) into an AST2700-A1 SPI flash image (ASTH secure-boot
// header) using imgtools.
//
// For fstart-booted targets (all others) it builds fstart and
// assembles the whole CE0 flash with cairn as the payload; write it off-board
// with an SPI programmer. The output directory also holds cairn.elf and
// SHA256SUMS.
//
// The BootMCU firmware is either supplied prebuilt via bootMcuFmc (skips the
// Rust build — useful where the StageX Rust image is unavailable) or built from
// the mcu-runtime Rust sources (requires mcuRuntime/aspeedRs/
// aspeedData and a musl-compatible StageX rustImage; core is built via
// -Zbuild-std, so no prebuilt riscv32 std is needed).
//
// A1 ONLY. The A2 image is NOT a drop-in re-stitch: A2 replaces the ASTH header
// with a Caliptra "FLSH" container carrying a signed ATMN SoC auth-manifest, and
// the BootMCU FMC must be linked at GSRAM base 0x14B80000 (A1 links at
// 0x14B80A00 and faults the instant the A2 ROM enters it). The manifest is
// signed by the vendor cptra_imgtool over the exact FMC+payload bytes, which is
// not reproducible in-container, so A2 is produced by tools/a2/gen-a2-image.sh
// (which builds the A2 FMC, generates+signs the manifest and stitches FLSH).
//
// silicon selects the bmc-pb subdirectory; buildTags overrides the payload build
// tags for board variants, and lab adds the lab tag to them.
func (m *Cairn) Image(
	ctx context.Context,
	// +defaultPath="."
	src *dagger.Directory,
	// +default="ast2700-dcscm-evb"
	target string,
	// cairn's revision, recorded in the image ("local" when unset).
	// +optional
	revision string,
	// bmcPb holds the non-redistributable vendor prebuilts (Caliptra FW, DDR
	// training, DP FW); the AST2700 image needs it — there is no public default.
	// +optional
	bmcPb *dagger.Directory,
	// +optional
	tamago *dagger.Directory,
	// +optional
	core *dagger.Directory,
	// +optional
	scree *dagger.Directory,
	// +optional
	natsServer *dagger.Directory,
	// +optional
	aspeedGo *dagger.Directory,
	// +optional
	lneto *dagger.Directory,
	// +optional
	schema *dagger.Directory,
	// +optional
	dmtf *dagger.Directory,
	// +optional
	redfish *dagger.Directory,
	// +optional
	facet *dagger.Directory,
	// +optional
	bootMcuFmc *dagger.File,
	// +optional
	mcuRuntime *dagger.Directory,
	// +optional
	aspeedRs *dagger.Directory,
	// +optional
	aspeedData *dagger.Directory,
	// +optional
	// +ignore=["target"]
	fstart *dagger.Directory,
	// +default="stagex/pallet-rust:sx2026.06.0"
	rustImage string,
	// +default="a1"
	silicon string,
	// +default="32M"
	imageSize string,
	// +default="cairn_ast2700_a1.bin"
	outputName string,
	// +default=""
	buildTags string,
	// lab adds the lab build tag to the payload: fault
	// injection, which production images do not carry.
	// +optional
	lab bool,
	// openBridges leaves the host its ways into the BMC, for work on the board
	// from its host: whoever controls the host then owns the BMC. Never for an
	// image that somebody else gets.
	// +optional
	openBridges bool,
) (*dagger.Directory, error) {
	t, err := lookupTarget(target)
	if err != nil {
		return nil, err
	}
	s, err := resolveSources(ctx, revision, src, tamago, core, scree, natsServer, aspeedGo, lneto, schema, dmtf, redfish, facet)
	if err != nil {
		return nil, err
	}
	buildTags = withLab(t, commaTags(buildTags), lab)
	if openBridges {
		if !t.hostBridges {
			return nil, fmt.Errorf("image: %s has no host bridges to leave open", target)
		}
		buildTags = addTag(t, buildTags, openBridgesTag)
	}
	if t.fstartBoard != "" {
		out, err := m.fstartOut(ctx, s, t, buildTags, fstart)
		if err != nil {
			return nil, err
		}
		return out.Sync(ctx)
	}
	if bmcPb == nil {
		return nil, fmt.Errorf("image: --bmc-pb is required for %s", target)
	}
	if rustImage == "" {
		rustImage = stagexRust
	}
	if silicon == "" {
		silicon = "a1"
	}
	if silicon == "a2" {
		return nil, fmt.Errorf("image: --silicon a2 is not built here — the A2 FLSH image needs a vendor-signed ATMN SoC manifest (cptra_imgtool, not reproducible in-container) and the BootMCU FMC linked for A2 (0x14B80000). Use tools/a2/gen-a2-image.sh, which builds the A2 FMC, generates and signs the manifest, and stitches the FLSH container")
	}
	if silicon != "a1" {
		return nil, fmt.Errorf("image: unsupported silicon %q (want a1; for a2 use tools/a2/gen-a2-image.sh)", silicon)
	}
	if imageSize == "" {
		imageSize = "32M"
	}
	if outputName == "" {
		outputName = "cairn_ast2700_a1.bin"
	}
	ctr := m.imageContainer(s, bmcPb)

	// BootMCU firmware: use the prebuilt FMC when provided, else build from the
	// Rust sources (resolved from public GitHub when not supplied).
	if bootMcuFmc != nil {
		ctr = ctr.WithFile("/out/rot_ast2700_bootmcu.fmc.bin", bootMcuFmc)
	} else {
		firmware := m.bootMCUFirmwareELF(rustImage,
			orRepo(mcuRuntime, "mcu-runtime", branchMain),
			orRepo(aspeedRs, "aspeed-rs", branchMain),
			orRepo(aspeedData, "aspeed-data", branchMain))
		ctr = m.bootMCU(ctr, firmware)
	}

	return stitchA1(ctr, s, t, buildTags, imageSize, outputName).Sync(ctx)
}

// stitchA1 builds the payload of t in ctr, an imageContainer with the firmware of
// the BootMCU, and stitches both and the prebuilts into an SPI flash image for A1
// silicon. It returns everything in /out.
func stitchA1(ctr *dagger.Container, s *sources, t buildTarget, buildTags, size, name string) *dagger.Directory {
	const pb = "/build/bmc-pb/ast2700a1"
	return withELF(ctr.WithWorkdir("/build/cairn"), s, t, buildTags, "/out/cairn.elf").
		WithExec([]string{"llvm-objcopy", "-O", "binary", "/out/cairn.elf", "/out/cairn.raw.bin"}).
		// Stitch the SPI flash image.
		WithExec([]string{
			"imgtools", "spi-image",
			"--caliptra", pb + "/caliptra-fw.bin",
			"--fmc", "/out/rot_ast2700_bootmcu.fmc.bin",
			"--prebuilt", "1:" + pb + "/ddr4_pmu_train_imem.bin",
			"--prebuilt", "2:" + pb + "/ddr4_pmu_train_dmem.bin",
			"--prebuilt", "3:" + pb + "/ddr4_2d_pmu_train_imem.bin",
			"--prebuilt", "4:" + pb + "/ddr4_2d_pmu_train_dmem.bin",
			"--prebuilt", "5:" + pb + "/ddr5_pmu_train_imem.bin",
			"--prebuilt", "6:" + pb + "/ddr5_pmu_train_dmem.bin",
			"--prebuilt", "7:" + pb + "/dp_fw.bin",
			"--psp-payload", "/out/cairn.raw.bin",
			"--psp-elf", "/out/cairn.elf",
			"--size", size,
			"--output", "/out/" + name,
		}).
		Directory("/out")
}

// Smoke boots a target's flash image in femu, saves a hostname to the flash
// store, reboots through the watchdog and fstart, and passes once the second
// boot reads the hostname back and answers HTTPS requests from outside. A
// second run does the reboot over the shared port, and for the lab image a
// third has the watchdog reset a stalled supervisor while the store is written,
// and a fourth plays the fault-injection matrix (faultSteps): faults the
// supervisor contains, a restart, a stalled supervisor loop that the watchdog
// resets, and runtime crashes that leave a crash record. What it does with the
// other targets is at smokeBasic.
// It returns the console output.
func (m *Cairn) Smoke(
	ctx context.Context,
	// +defaultPath="."
	src *dagger.Directory,
	// +default="gigabyte-mj11-ec1-bmc"
	target string,
	// cairn's revision, recorded in the image ("local" when unset).
	// +optional
	revision string,
	// +optional
	tamago *dagger.Directory,
	// +optional
	core *dagger.Directory,
	// +optional
	scree *dagger.Directory,
	// +optional
	natsServer *dagger.Directory,
	// +optional
	aspeedGo *dagger.Directory,
	// +optional
	lneto *dagger.Directory,
	// +optional
	schema *dagger.Directory,
	// +optional
	dmtf *dagger.Directory,
	// +optional
	redfish *dagger.Directory,
	// +optional
	facet *dagger.Directory,
	// +optional
	// +ignore=["target"]
	fstart *dagger.Directory,
	// +optional
	// +ignore=["target"]
	femu *dagger.Directory,
	// lab boots the lab image and injects faults too.
	// +optional
	lab bool,
) (string, error) {
	t, err := lookupTarget(target)
	if err != nil {
		return "", err
	}
	if t.femuMachine == "" {
		return "", fmt.Errorf("smoke: no femu machine for %s", target)
	}
	if lab && !t.lab {
		return "", fmt.Errorf("smoke: %s has no fault injection", target)
	}
	s, err := resolveSources(ctx, revision, src, tamago, core, scree, natsServer, aspeedGo, lneto, schema, dmtf, redfish, facet)
	if err != nil {
		return "", err
	}
	if femu == nil {
		femu = dag.Git(femuGit).Commit(femuRef).Tree()
	}
	if t.fstartBoard == "" {
		return smokeBasic(ctx, t, m.smokeImageAST2700(s, t), femu)
	}
	out, err := m.fstartOut(ctx, s, t, withLab(t, "", lab), fstart)
	if err != nil {
		return "", err
	}
	if t.basicSmoke != nil {
		return smokeBasic(ctx, t, out, femu)
	}
	// The synthetic SKU EEPROM gives MAC1 its own address, to tell the ports apart.
	sku := m.base(s).
		WithEnvVariable("GOWORK", "/build/go.work").
		WithEnvVariable("GOOS", "linux").
		WithEnvVariable("GOARCH", "amd64").
		WithoutEnvVariable("GOARM").
		WithExec([]string{"mkdir", "-p", "/out"}).
		WithExec([]string{"go", "run", "./target/gigabyte-mj11-ec1-bmc/sku/skutest/cmd/mkeeprom", "-o", "/out/sku.bin"}).
		File("/out/sku.bin")
	runner := dag.Container().
		From(fstartImage).
		WithExec([]string{"sh", "-c", "apt-get update -qq && apt-get install -y -qq --no-install-recommends curl >/dev/null"}).
		WithFile("/usr/local/bin/femu", femuBinary(femu)).
		WithFile("/sku.bin", sku).
		WithDirectory("/image", out)

	// The access log is off and the console (stderr) is returned. help goes
	// in at the first prompt, show net once the DHCP server of femu leased
	// an address, net ping to its gateway when show net lists it, ncsi when
	// all three requests were answered, show net once the NC-SI sideband of
	// the emulated host NIC is active and lists its link, power status, power
	// on, identify, show sensors, show fans, power cycle, which holds the power button for
	// six seconds, and user list, which must say that Redfish waits for an
	// administrator. An administrator is made and the HTTPS listener has to
	// come up, then Redfish is opted out, a hostname set and everything saved,
	// and the reboot comes. The second boot has to read the hostname back and report
	// Redfish disabled with the account still there, and serve again, with the
	// certificates of the first boot, once it is turned on. Then smokeHTTPS
	// asks it over the network. A BMC without a lease, a working ping or an
	// NC-SI channel never gets that far, and femu exits within the instruction
	// budget when it stops short, which smokeHTTPS takes for a failure.
	femuBase := "femu --machine " + t.femuMachine + " --no-trace" +
		" --bmc-ncsi dhcp --bmc-eeprom 7:51=/sku.bin --max-instructions "
	femuArgs := femuBase + femuMaxInstructions
	steps := []string{
		`\ncairn#=help\r`,
		`DHCP lease=show net\r`,
		smokeLease + `=net ping 10.0.2.2\r`,
		smokePing + `=ncsi\r`,
		smokeNCSI + `=show net\r`,
		smokeNCSILink + `=power status\r`,
	}
	steps = append(steps,
		smokePower+`=power on\r`,
		smokePowerOn+`=identify on\r`,
		smokeIdentify+`=show sensors\r`,
		smokeSensor+`=\r`,
		smokeFanHeld+`=show fans\r`)
	last := smokeFan
	if lab {
		// From here on the fan is driven, also through the power cycle.
		steps = append(steps,
			last+`=fan duty 50\r`,
			smokeFanDuty+`=fan auto\r`)
		last = smokeFanAuto
	}
	steps = append(steps, last+`=power cycle\r`)
	last = smokePowerCycle
	if lab {
		steps = append(steps, last+`=fault panic-child\r`)
		last = smokeFault
	}
	steps = append(steps,
		last+`=user list\r`,
		smokeNoAdmin+`=user add admin Administrator\r`,
		`New password for admin: =`+redfishPassword+`\r`,
		`Repeat the password: =`+redfishPassword+`\r`,
		smokeServing+`=user list\r`,
		smokeListening+`=redfish off\r`,
		smokeOptOut+`=config set hostname smoke\r`,
		`staged: hostname=config save\r`,
		`settings apply at the next boot=reboot\r`,
		`Type 'help' for commands.=config get hostname\r`,
		smokeSaved+`=\r`,
		`INF network: DHCP lease=user list\r`,
		smokeDisabled+`=redfish on\r`,
		smokeServing+`=webui on\r`)
	dedicated, err := runner.WithExec([]string{"sh", "-c",
		femuArgs + " --bmc-hostfwd tcp::8443-:443 --bmc-hostfwd tcp::8080-:80" + serialSends(steps) +
			" /image/*.pflash > /tmp/femu.log 2>&1 &\n" + smokeHTTPS}).
		Stdout(ctx)
	if err != nil {
		return "", err
	}
	if err := checkHelp(dedicated, lab); err != nil {
		return "", fmt.Errorf("%w\n%s", err, dedicated)
	}
	if n := strings.Count(dedicated, smokeBridges); t.hostBridges && n != 2 {
		return "", fmt.Errorf("smoke: %d of 2 boots closed the host bridges\n%s", n, dedicated)
	}

	if !smokeRail.MatchString(dedicated) {
		return "", fmt.Errorf("smoke: show sensors has no plausible P_3V3A\n%s", dedicated)
	}
	if got := smokeTemperature.FindAllString(dedicated, -1); len(got) != 2 {
		return "", fmt.Errorf("smoke: show sensors has the temperatures %q, want two\n%s", got, dedicated)
	}
	if !strings.Contains(dedicated, smokePanel) {
		return "", fmt.Errorf("smoke: the buttons of the front panel were not taken over\n%s", dedicated)
	}

	// The shared port selected in the store of the same image: the setting
	// has to survive the reboot, and the lease and the ping then come through
	// the NC-SI channel, from the other network of femu, with the address of
	// MAC1.
	steps = []string{
		`\ncairn#=help\r`,
		`DHCP lease=config set mgmt_iface shared\r`,
		`staged: mgmt_iface=config save\r`,
		`settings apply at the next boot=reboot\r`,
		`DHCP lease=show net\r`,
		smokeSharedMAC + `=net ping 10.0.3.2\r`,
		smokePing + `=config get mgmt_iface\r`,
	}
	sharedOut, err := runner.WithExec([]string{"sh", "-c",
		femuArgs + serialSends(steps) + " --expect-serial '" + smokeSharedSaved + "' /image/*.pflash 2>&1"}).
		Stdout(ctx)
	if err != nil {
		return "", err
	}
	report := dedicated + "\n--- shared ---\n" + sharedOut
	if !lab {
		return report, nil
	}

	// Writes to the store must not feed the watchdog: a stalled supervisor
	// has to end in a reset while they go on, and the next boot has to find
	// every record that was acknowledged. The empty lines wait for the stall
	// and for the feeder to notice it, so that no other reset counts.
	stressOut, err := runner.WithExec([]string{"sh", "-c",
		femuBase + faultMaxInstructions + serialSends([]string{
			`DHCP lease=fault stall-writing\r`,
			`the supervisor loop is blocked=\r`,
			`watchdog: pulse stopped=\r`,
			`Type 'help' for commands.=fault stored\r`,
			`last record =show system\r`,
		}) + " --expect-serial 'Boot:        #2, reset by watchdog' /image/*.pflash 2>&1"}).
		Stdout(ctx)
	if err != nil {
		return "", err
	}
	if err := checkStress(stressOut); err != nil {
		return "", fmt.Errorf("%w\n%s", err, stressOut)
	}
	report += "\n--- store writes ---\n" + stressOut

	faults, err := playFaults(ctx, runner, t.femuMachine)
	if err != nil {
		return "", err
	}
	return report + "\n--- faults ---\n" + faults, nil
}

// checkHelp reports that help shows the fault command in a production image, or
// lacks it in the lab image.
func checkHelp(console string, lab bool) error {
	switch shown := strings.Contains(console, "\n  fault "); {
	case shown && !lab:
		return fmt.Errorf("smoke: the production image has the lab command fault")
	case !shown && lab:
		return fmt.Errorf("smoke: help does not show the lab command fault")
	}
	return nil
}

// serialSends renders femu --serial-send options, each waiting for the console
// text before the = of its step and typing what follows.
func serialSends(steps []string) string {
	var b strings.Builder
	for _, step := range steps {
		b.WriteString(" --serial-send '" + strings.ReplaceAll(step, "'", `'"'"'`) + "'")
	}
	return b.String()
}

// smokeRedfish is the start of a shell script that waits for the second boot of the
// femu in the background to serve Redfish, and then asks it for the service root,
// which needs no login, and for a resource that does. http is the version it has
// to answer with. curl offers h2, which a listener that advertises it without
// serving it leaves hanging. The certificates are self-signed and not checked
// here, the validators do that.
const smokeRedfish = `femu=$!
fail() { cat /tmp/femu.log; echo "smoke: $1"; kill $femu 2>/dev/null; exit 1; }
until [ "$(grep -c '` + smokeServing + `' /tmp/femu.log)" -ge 2 ]; do
	kill -0 $femu 2>/dev/null || fail "femu ended before the second boot served Redfish"
	sleep 0.2
done
grep -q '` + smokeCertsKept + `' /tmp/femu.log || fail "the second boot did not find the certificates of the first"
get() {
	start=$(date +%s)
	got=$(curl -ksS --compressed --max-time 120 -o /tmp/body -w '%{http_code} HTTP/%{http_version}' "https://127.0.0.1:8443$1" 2>&1)
	echo "smoke: GET $1: $got after $(($(date +%s) - start)) s" >> /tmp/femu.log
	[ "$got" = "$2 HTTP/$http" ] || fail "GET $1 gave $got, want $2 over HTTP/$http"
}
get /redfish/v1/ 200
get /redfish/v1/Systems 401
`

// smokeHTTPS goes on after smokeRedfish with the page and the script of the web UI,
// and asks port 80 for its redirect.
const smokeHTTPS = "http=1.1\n" + smokeRedfish + `until grep -q '` + smokeRedirect + `' /tmp/femu.log; do
	kill -0 $femu 2>/dev/null || fail "femu ended before port 80 was open"
	sleep 0.2
done
get / 200
script=$(grep -o '/_app/immutable/bundle[^"]*js' /tmp/body | head -n 1)
[ -n "$script" ] || fail "the page of the web UI names no script"
get "$script" 200
get /_app/immutable/gone.js 404
got=$(curl -sS --max-time 60 -o /dev/null -w '%{http_code} %{redirect_url}' -H 'Host: bmc.test:80' http://127.0.0.1:8080/nodes?x=1 2>&1)
[ "$got" = "307 https://bmc.test/nodes?x=1" ] || fail "port 80 gave $got"
got=$(curl -sS --max-time 60 -o /dev/null -w '%{http_code}' -d x=1 http://127.0.0.1:8080/redfish/v1/ 2>&1)
[ "$got" = 403 ] || fail "a POST to port 80 gave $got"
echo "smoke: port 80: ok" >> /tmp/femu.log
kill $femu
cat /tmp/femu.log
`

// Ci runs the full pipeline: build every target's ELF and the host simulator,
// run the host unit tests, lint, the Redfish validators against the simulator,
// and boot the MJ11 lab image in femu.
func (m *Cairn) Ci(
	ctx context.Context,
	// +defaultPath="."
	src *dagger.Directory,
	// cairn's revision, recorded in the images ("local" when unset).
	// +optional
	revision string,
	// +optional
	tamago *dagger.Directory,
	// +optional
	core *dagger.Directory,
	// +optional
	scree *dagger.Directory,
	// +optional
	natsServer *dagger.Directory,
	// +optional
	aspeedGo *dagger.Directory,
	// +optional
	lneto *dagger.Directory,
	// +optional
	schema *dagger.Directory,
	// +optional
	dmtf *dagger.Directory,
	// +optional
	redfish *dagger.Directory,
	// +optional
	facet *dagger.Directory,
) (string, error) {
	s, err := resolveSources(ctx, revision, src, tamago, core, scree, natsServer, aspeedGo, lneto, schema, dmtf, redfish, facet)
	if err != nil {
		return "", err
	}
	var out string
	for _, name := range targetNames {
		ctr := m.elf(targets[name], s, false)
		if targets[name].fansHeld {
			ctr = ctr.WithExec([]string{"sh", "-c", "! grep -q " + fanDriver + " /out/cairn.elf || { echo 'the image can drive the fans'; exit 1; }"})
		}
		if _, err := ctr.Sync(ctx); err != nil {
			return "", fmt.Errorf("build %s: %w", name, err)
		}
		out += "build " + name + ": ok\n"
		if !targets[name].lab {
			continue
		}
		ctr = m.elf(targets[name], s, true)
		if targets[name].fansHeld {
			// Or the check above looks for the wrong name.
			ctr = ctr.WithExec([]string{"grep", "-q", fanDriver, "/out/cairn.elf"})
		}
		if _, err := ctr.Sync(ctx); err != nil {
			return "", fmt.Errorf("build %s (lab): %w", name, err)
		}
		out += "build " + name + " (lab): ok\n"
	}
	if _, err := m.simBinary(s).Sync(ctx); err != nil {
		return "", fmt.Errorf("build sim: %w", err)
	}
	out += "build sim: ok\n"
	if _, err := m.Test(ctx, src, tamago, core, scree, natsServer, aspeedGo, lneto, schema, dmtf, redfish, facet); err != nil {
		return "", fmt.Errorf("test: %w", err)
	}
	out += "test: ok\n"
	linted, err := m.lint(ctx, s)
	if err != nil {
		return "", fmt.Errorf("lint: %w", err)
	}
	out += linted + "\n"
	if _, err := checkReports(ctx, m.redfishValidate(s), false); err != nil {
		return "", fmt.Errorf("redfish-validate: %w", err)
	}
	out += "redfish-validate: ok\n"
	// The plain smoke test of the pipeline boots the production image, which
	// has no fault injection; the lab image is booted here so that the
	// fault matrix of the resilience gate stays tested.
	if _, err := m.Smoke(ctx, src, "gigabyte-mj11-ec1-bmc", revision, tamago, core, scree, natsServer, aspeedGo, lneto, schema, dmtf, redfish, facet, nil, nil, true); err != nil {
		return "", fmt.Errorf("smoke (lab): %w", err)
	}
	return out + "smoke gigabyte-mj11-ec1-bmc (lab): ok\n", nil
}

// sitecustomize makes the name of the BMC resolve to the host in Python, for
// the requests library and for the sockets that the Protocol Validator opens
// itself.
const sitecustomize = `import socket

_getaddrinfo = socket.getaddrinfo


def getaddrinfo(host, *args, **kwargs):
    return _getaddrinfo("127.0.0.1" if host == "mj11-ec1-bmc" else host, *args, **kwargs)


socket.getaddrinfo = getaddrinfo

_connect = socket.socket.connect


def connect(self, address):
    if isinstance(address, tuple) and address and address[0] == "mj11-ec1-bmc":
        address = ("127.0.0.1",) + tuple(address[1:])
    return _connect(self, address)


socket.socket.connect = connect
`

// validatorBase is a Python container with the validators of the redfish
// tree installed, and the profiles. Its working directory is the redfish
// tree, where scripts/validate.sh expects to be.
func validatorBase(s *sources) *dagger.Container {
	profiles := dag.Git(ocpProfilesGit).Commit(ocpProfilesRef).Tree()
	return dag.Container().
		From(validatorImage).
		WithMountedCache("/root/.cache/pip", dag.CacheVolume("cairn-pip")).
		WithExec([]string{"sh", "-c", "apt-get update -qq && apt-get install -y -qq --no-install-recommends curl openssl ca-certificates >/dev/null"}).
		WithDirectory("/redfish", s.redfish).
		WithWorkdir("/redfish").
		WithExec([]string{"python", "-m", "venv", "third_party/.venv"}).
		WithExec([]string{"third_party/.venv/bin/python", "-m", "pip", "install", "--quiet", "--disable-pip-version-check", "-r", "scripts/validators.txt"}).
		// /etc/hosts is read-only in a container, so the validators get the name
		// the certificate of the emulated BMC carries from Python itself.
		WithNewFile("/tmp/sitecustomize.py", sitecustomize).
		WithExec([]string{"sh", "-c", "cp /tmp/sitecustomize.py $(third_party/.venv/bin/python -c 'import site; print(site.getsitepackages()[0])')/"}).
		WithFile("/redfish/profiles/OCPBaselineHardwareManagement.v1_1_1.json", profiles.File(ocpProfile)).
		WithFile("/profiles/OCPBaselineHardwareManagement.v1_0_1.json", profiles.File(ocpBaseline101)).
		WithFile("/profiles/OCPServerHardwareManagement.v1_0_0.json", profiles.File(ocpServerProfile)).
		// The profile writes its version "1,0,0", which its own schema refuses.
		WithExec([]string{"sed", "-i", `s/"1,0,0"/"1.0.0"/`, "/profiles/OCPServerHardwareManagement.v1_0_0.json"})
}

// runValidators runs scripts/validate.sh in ctr against url, after start,
// which brings the service up, and the OCP Server profile in the Interop
// Validator. The reports and the exit status of each land in /reports:
// validate.log, STATUS (the exit status of validate.sh), server-profile.log
// (what the OCP Server profile would still need, informational), and the
// directories the validators write.
func runValidators(ctr *dagger.Container, protocolBaseline *dagger.File, start, url, caBundle string) *dagger.Directory {
	script := start + `
status=0
REDFISH_URL=` + url + ` REDFISH_USER=admin REDFISH_PASSWORD='` + redfishPassword + `' \
	REDFISH_CA_BUNDLE=` + caBundle + ` REDFISH_BASELINE=/baseline.txt REDFISH_LOGDIR=/reports \
	scripts/validate.sh > /reports/validate.log 2>&1 || status=$?
echo "$status" > /reports/STATUS
# The OCP Server profile is not a gate: it lists what a server BMC would need.
REQUESTS_CA_BUNDLE=` + caBundle + ` SSL_CERT_FILE=` + caBundle + ` third_party/.venv/bin/rf_interop_validator \
	-r ` + url + ` -u admin -p '` + redfishPassword + `' --authtype Basic --logdir /reports/ocp-server \
	/profiles/OCPServerHardwareManagement.v1_0_0.json > /reports/server-profile.log 2>&1 || true
tail -n 3 /reports/validate.log
`
	return ctr.
		WithFile("/baseline.txt", protocolBaseline).
		WithExec([]string{"mkdir", "-p", "/reports"}).
		WithExec([]string{"bash", "-c", script}).
		Directory("/reports")
}

// simBinary builds the host simulator as a static binary. It leaves HTTP/2
// out like the image of the board, so that clients negotiate what they would
// with the BMC.
func (m *Cairn) simBinary(s *sources) *dagger.File {
	return withFacet(m.base(s), s, facetTag).
		WithEnvVariable("GOOS", "linux").
		WithEnvVariable("GOARCH", "amd64").
		WithEnvVariable("CGO_ENABLED", "0").
		WithoutEnvVariable("GOARM").
		WithExec([]string{"mkdir", "-p", "/out"}).
		WithExec([]string{"go", "build", "-trimpath", "-tags", "nethttpomithttp2," + facetTag, "-o", "/out/cairn-sim", "./target/sim"}).
		File("/out/cairn-sim")
}

// Sim returns the host simulator of the MJ11 BMC as a service: the services,
// the Redfish API and the fake board of the target, over the same
// post-quantum HTTPS, with an administrator that exists from the start. Its
// device certificates are kept between runs, so that a browser exception for
// them stays valid. Run it with
//
//	dagger call sim --password env://CAIRN_SIM_ADMIN_PASSWORD up --ports 8443:8443
//
// and open https://localhost:8443/ or https://localhost:8443/redfish/v1/. The console of the simulator
// needs a terminal; `go run ./target/sim` has one.
func (m *Cairn) Sim(
	ctx context.Context,
	// +defaultPath="."
	src *dagger.Directory,
	// password of the administrator.
	password *dagger.Secret,
	// name of the administrator.
	// +default="admin"
	admin string,
	// +optional
	tamago *dagger.Directory,
	// +optional
	core *dagger.Directory,
	// +optional
	scree *dagger.Directory,
	// +optional
	natsServer *dagger.Directory,
	// +optional
	aspeedGo *dagger.Directory,
	// +optional
	lneto *dagger.Directory,
	// +optional
	schema *dagger.Directory,
	// +optional
	dmtf *dagger.Directory,
	// +optional
	redfish *dagger.Directory,
	// +optional
	facet *dagger.Directory,
) (*dagger.Service, error) {
	s, err := resolveSources(ctx, "", src, tamago, core, scree, natsServer, aspeedGo, lneto, schema, dmtf, redfish, facet)
	if err != nil {
		return nil, err
	}
	return dag.Container().
		WithFile("/usr/local/bin/cairn-sim", m.simBinary(s)).
		WithMountedCache("/cache", dag.CacheVolume("cairn-sim-cache")).
		WithEnvVariable("XDG_CACHE_HOME", "/cache").
		WithSecretVariable("CAIRN_SIM_ADMIN_PASSWORD", password).
		WithExposedPort(simPort).
		AsService(dagger.ContainerAsServiceOpts{
			Args: []string{"cairn-sim", "-admin", admin, "-listen", fmt.Sprintf("0.0.0.0:%d", simPort)},
		}), nil
}

// RedfishValidate runs the DMTF Redfish Service, Interop (OCP Baseline
// Hardware Management v1.1.1) and Protocol validators against the Redfish
// resources of the MJ11 on a host, served by the simulator (target/sim): the
// real handler, the real post-quantum HTTPS service and argon2id accounts,
// with fake board data. It returns the reports, and fails when a gate did,
// unless keepReports is set. server-profile.log shows what the OCP Server profile
// would additionally need.
func (m *Cairn) RedfishValidate(
	ctx context.Context,
	// +defaultPath="."
	src *dagger.Directory,
	// +optional
	tamago *dagger.Directory,
	// +optional
	core *dagger.Directory,
	// +optional
	scree *dagger.Directory,
	// +optional
	natsServer *dagger.Directory,
	// +optional
	aspeedGo *dagger.Directory,
	// +optional
	lneto *dagger.Directory,
	// +optional
	schema *dagger.Directory,
	// +optional
	dmtf *dagger.Directory,
	// +optional
	redfish *dagger.Directory,
	// +optional
	facet *dagger.Directory,
	// keepReports returns the reports of a failed validation instead of an error.
	// +optional
	keepReports bool,
) (*dagger.Directory, error) {
	s, err := resolveSources(ctx, "", src, tamago, core, scree, natsServer, aspeedGo, lneto, schema, dmtf, redfish, facet)
	if err != nil {
		return nil, err
	}
	return checkReports(ctx, m.redfishValidate(s), keepReports)
}

func (m *Cairn) redfishValidate(s *sources) *dagger.Directory {
	start := `CAIRN_SIM_ADMIN_PASSWORD='` + redfishPassword + `' XDG_CACHE_HOME=/tmp/cache \
	cairn-sim -admin admin -listen 127.0.0.1:8443 -ca-out /tmp/ca.pem > /reports-sim.log 2>&1 &
for i in $(seq 1 60); do curl -fsS --cacert /tmp/ca.pem -o /dev/null https://localhost:8443/redfish/v1 2>/dev/null && break; sleep 0.5; done
mkdir -p /reports
# The validators fetch the schemas of dmtf.org with the same trust store.
cat /etc/ssl/certs/ca-certificates.crt /tmp/ca.pem > /tmp/bundle.pem
`
	ctr := validatorBase(s).WithFile("/usr/local/bin/cairn-sim", m.simBinary(s))
	return runValidators(ctr, s.src.File(protocolBaselineFile), start, "https://localhost:8443", "/tmp/bundle.pem")
}

// protocolBaselineFile lists the Protocol Validator assertions the MJ11
// service is known to fail: those of redfish's own baseline, which the
// service shares, less the two that HTTPS fixes.
const protocolBaselineFile = "tools/redfishvalidate/protocol-baseline.txt"

// checkReports returns the reports, or an error if STATUS in them, which is the
// exit status of validate.sh or what went wrong before it ran, is not 0. keep
// returns them in that case too.
func checkReports(ctx context.Context, reports *dagger.Directory, keep bool) (*dagger.Directory, error) {
	status, err := reports.File("STATUS").Contents(ctx)
	if err != nil {
		return nil, err
	}
	status = strings.TrimSpace(status)
	if status == "0" || keep {
		return reports, nil
	}
	logs := ""
	for _, name := range []string{"femu.log", "validate.log"} {
		// Which of them there are depends on the validation and how far it got.
		if text, err := reports.File(name).Contents(ctx); err == nil {
			logs += "\n--- " + name + "\n" + text[max(0, len(text)-4096):]
		}
	}
	return nil, fmt.Errorf("the validation failed (status %s); export the reports with --keep-reports%s", status, logs)
}

// RedfishValidateFemu runs the same validators as RedfishValidate against
// the cairn image of the MJ11 booted in femu, over a TCP port that femu
// forwards from the host to the BMC. It creates the administrator on the
// serial console like a person would, waits for the HTTPS service, takes the
// certificates from the handshake and validates. The emulated core is slower
// than the board, so this takes long. It returns the reports, with femu.log,
// the console of the BMC, and fails when a gate did, unless keepReports is set.
func (m *Cairn) RedfishValidateFemu(
	ctx context.Context,
	// +defaultPath="."
	src *dagger.Directory,
	// +optional
	revision string,
	// +optional
	tamago *dagger.Directory,
	// +optional
	core *dagger.Directory,
	// +optional
	scree *dagger.Directory,
	// +optional
	natsServer *dagger.Directory,
	// +optional
	aspeedGo *dagger.Directory,
	// +optional
	lneto *dagger.Directory,
	// +optional
	schema *dagger.Directory,
	// +optional
	dmtf *dagger.Directory,
	// +optional
	redfish *dagger.Directory,
	// +optional
	facet *dagger.Directory,
	// +optional
	// +ignore=["target"]
	fstart *dagger.Directory,
	// +optional
	// +ignore=["target"]
	femu *dagger.Directory,
	// keepReports returns the reports of a failed validation instead of an error.
	// +optional
	keepReports bool,
) (*dagger.Directory, error) {
	t := targets["gigabyte-mj11-ec1-bmc"]
	s, err := resolveSources(ctx, revision, src, tamago, core, scree, natsServer, aspeedGo, lneto, schema, dmtf, redfish, facet)
	if err != nil {
		return nil, err
	}
	out, err := m.fstartOut(ctx, s, t, "", fstart)
	if err != nil {
		return nil, err
	}
	if femu == nil {
		femu = dag.Git(femuGit).Commit(femuRef).Tree()
	}
	// The administrator is made on the console as a person does; the
	// certificates of the handshake, one per signature algorithm the client
	// can ask for, are what the validators trust, together with the usual CAs
	// for the schemas of dmtf.org.
	start := `mkdir -p /reports
femu --machine ast2500 --no-trace --max-instructions 2000000000000 --bmc-hostfwd tcp::8443-:443 \
	--serial-send '\ncairn#=user add admin Administrator\r' \
	--serial-send 'New password for admin: =` + redfishPassword + `\r' \
	--serial-send 'Repeat the password: =` + redfishPassword + `\r' \
	/image/*.pflash > /reports/femu.log 2>&1 &
for i in $(seq 1 600); do grep -q '` + smokeServing + `' /reports/femu.log && break; kill -0 $! || break; sleep 1; done
grep -q '` + smokeServing + `' /reports/femu.log || { echo 'the BMC never served' > /reports/STATUS; exit 0; }
: > /tmp/ca.pem
for alg in "" "-sigalgs ECDSA+SHA384"; do
	openssl s_client -connect 127.0.0.1:8443 -servername mj11-ec1-bmc $alg </dev/null 2>/dev/null | openssl x509 >> /tmp/ca.pem
done
cat /etc/ssl/certs/ca-certificates.crt /tmp/ca.pem > /tmp/bundle.pem
# curl offers h2 first: a listener that advertises it without serving it hangs
# here, where the validators, which speak HTTP/1.1, would not notice.
curl -sS --max-time 300 --cacert /tmp/bundle.pem --resolve mj11-ec1-bmc:8443:127.0.0.1 \
	-o /dev/null -w '%{http_code} HTTP/%{http_version}\n' https://mj11-ec1-bmc:8443/redfish/v1/ > /reports/curl.log 2>&1 \
	&& grep -qx '200 HTTP/1.1' /reports/curl.log || { echo 'curl did not get 200 over HTTP/1.1' > /reports/STATUS; exit 0; }
`
	// The Protocol Validator gives up after 30 s. A password hash takes 22 to
	// 36 s in femu, 2 s on the board, and a request that creates an account
	// needs two when no check of the client's password is remembered.
	patient := `f=$(third_party/.venv/bin/python -c 'import redfish_protocol_validator as p; print(p.__path__[0])')
grep -rq 'timeout=30\b' --include='*.py' "$f" && grep -rl 'timeout=30\b' --include='*.py' "$f" | xargs sed -i 's/timeout=30\b/timeout=180/'`
	ctr := validatorBase(s).
		WithExec([]string{"bash", "-ec", patient}).
		WithFile("/usr/local/bin/femu", femuBinary(femu)).
		WithDirectory("/image", out)
	reports := runValidators(ctr, s.src.File(protocolBaselineFile), start, "https://mj11-ec1-bmc:8443", "/tmp/bundle.pem")
	return checkReports(ctx, reports, keepReports)
}
