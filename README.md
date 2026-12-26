# Cairn

Cairn is the Kyanite baseboard management controller (BMC) software stack. It is
a bare-metal BMC OS built with the [TamaGo](https://github.com/usbarmory/tamago)
framework: pure Go, no OS, no libc, no CGo. It shares the microkernel substrate
(`src.kyanite.computer/core`) with [vein](https://github.com/kyanitecomputer/vein), the Kyanite switch OS.

> **Status:** experimental — expect breaking changes.

The Gigabyte MJ11-EC1 is the first board with real hardware support: Ethernet with
DHCP, Redfish over HTTPS once an administrator exists, accounts and settings that
survive a restart, a log of the current boot and the power state of the host.
Cairn cannot switch the host's power yet. The AST2700 target has a serial console,
Ethernet and SSH, but no Redfish and no hardware management yet.

Cairn is the successor of [u-bmc](https://github.com/u-root/u-bmc), which is based on
Linux. It is a new code base for other boards, not an upgrade.

## Hardware

| Board | SoC | Notes |
|-------|-----|-------|
| Gigabyte MJ11-EC1 BMC | ASPEED AST2500 (ARM1176JZ-S, ARMv6 / arm) | booted by fstart |
| AST2700 DC-SCM EVB (AST2750-A1 DDR4) | ASPEED AST2700 (dual Cortex-A35, ARMv8-A / arm64) | 1 GB DRAM, CA35 view at `0x400000000` |

## Layout

Three layers, strictly by sharing scope (no layer imports one above it) — the
same split as vein:

```
target/ast2700-dcscm-evb/   AST2700 DC-SCM PLATFORM code. Everything hardware-specific.
  main.go                     entry point; assembles the microkernel via core/operator
  board/                      platform identity; imports the upstream TamaGo board
                              package for CA35 bring-up (no in-tree hardware code yet)
  chassis/                    baseboard-management driver (implements pkg/bmcdev.Chassis; stub)

target/gigabyte-mj11-ec1-bmc/  Gigabyte MJ11-EC1 BMC (AST2500, ARM1176JZ-S) PLATFORM code,
                              booted by fstart; console-first, with Redfish over HTTPS

target/sim/                 The MJ11 wiring on the host (GOOS=linux): fake board, RAM store,
                              host sockets. For developing and testing what sits on the BMC.

pkg/                        SHAREABLE across cairn targets; hardware-agnostic (deps on interfaces).
  bmcdev/                     baseboard-management interface + shared value types
  bmccmd/                     the console shell and the show, config and power commands
  sensor/                     measurements judged by limits, with their last values
  config/                     typed configuration layer (Defaults + Normalize pattern)
  redfishunit/                Redfish accounts, device certificates, service and console commands

.dagger/                    Dagger CI/build module
```

The microkernel substrate (service supervision, operator, telemetry, config
store) is the shared `src.kyanite.computer/core` module, consumed by both cairn
and vein. `target/ast2700-dcscm-evb/main.go` assembles it declaratively via
`core/operator` (a plain `operator.Config` — no functional options — with a
caller-owned service slice). A new platform adds a sibling `target/<platform>/`
implementing the `pkg/bmcdev` interface and reuses everything in `pkg/` and
`core/` unchanged.

## Patterns

Cairn follows the same embedded-friendly conventions as vein:

- **Configuration** is a default struct + normalize + inject, not functional
  options: `config.DefaultDefaults()` / `operator.DefaultConfig()`, overridden by
  value and normalized, with caller-owned storage. This keeps memory ownership
  explicit and avoids closure/slice allocation on memory-constrained targets.
- **Platform identity lives with the target.** `pkg/` holds no hardware detail;
  the factory hostname/IP/MAC and the concrete chassis driver are supplied by
  the target.
- **Everything is supervised.** Services implement `core/service.Service` and run
  under `core/operator`, which recovers panics and restarts per policy.

## Build

Everything is built with [Dagger](https://dagger.io), which fetches the TamaGo
fork (ASPEED support, `aspeed-next`), the shared Kyanite modules and the
tamago-go compiler release from public GitHub — so the whole flow builds from
public sources with no local checkouts and no toolchain setup beyond Dagger:

```bash
dagger call build export --path ./bin   # AST2700 DC-SCM EVB ELF → bin/cairn.elf
dagger call build --target gigabyte-mj11-ec1-bmc export --path ./bin
dagger call test                        # host unit tests (user_linux tag)
dagger call ci                          # build all targets + test + lint (what CI runs)
```

Pass `--<dir>` (e.g. `--core ../core`, `--tamago ../tamago`) to build against a
local checkout instead of the public default.

Public sources are pinned to their current commit, and the image records those
commits (`pkg/buildinfo`) and prints them at boot; a local override reads
`local`. Pass `--revision $(git rev-parse HEAD)` to record cairn's own commit.
The MJ11 image directory also holds a `REVISIONS` file that includes fstart.

The web UI, [facet](https://github.com/kyanitecomputer/facet), is embedded by
builds with the `facetui` tag (`pkg/facetui`). Dagger builds it from the commit in
`facetRef` (`.dagger/main.go`), or from `--facet <dir>`, and puts the SBOM of its
npm packages next to the image. For a build without Dagger, export it first with
`dagger call facet export --path pkg/facetui/build`. No other build needs Node.js.

| Target | SoC | GOARCH | Boot firmware |
|--------|-----|--------|---------------|
| `ast2700-dcscm-evb` | AST2700 (Cortex-A35) | `arm64` | BootMCU (mcu-runtime) |
| `gigabyte-mj11-ec1-bmc` | AST2500 (ARM1176JZ-S) | `arm`, `GOARM=6,softfloat` | fstart |

The AST2500 builds with `GOARM=6,softfloat`: the ARM1176JZ-S is ARMv6 and has
no VFP unit. TamaGo enables its MMU and caches, LDREX/STREX need them.

On the MJ11 the CPU idles in WFI until the next timer deadline, a supervised
service restarts the WDT1 watchdog every 5 s (30 s timeout, `wdt pause` tests
it), and `crypto/rand` is fed by the SCU random number generator after startup
health tests (`rng`). The console's `irq test` checks the VIC interrupt path
and `sleep <ms>` reports the CPU idle time.

### Full SPI flash image

```bash
# AST2700-A1: fully reproducible, in-container. --bmc-pb supplies the vendor
# prebuilts (Caliptra FW, DDR training, DP FW), which are not redistributable.
dagger call image --bmc-pb ../bmc-pb --silicon a1 export --path ./out

# AST2700-A2: FLSH container + vendor-signed ATMN SoC manifest. The manifest
# signing uses the vendor cptra_imgtool and is not reproducible in-container,
# so it runs on the host — see tools/a2/gen-a2-image.sh.
CPTRA_IMGTOOL=../cptra_imgtool PREBUILT=/path/to/a2-prebuilts \
    tools/a2/gen-a2-image.sh

# MJ11-EC1 BMC: fstart (fstart-io/fstart) with cairn as its ELF payload, as the
# whole 64 MiB CE0 flash. Signed with an ephemeral key: development only.
dagger call image --target gigabyte-mj11-ec1-bmc export --path ./out

# The same with the lab commands (net delay, md, mw, fault) for the silicon test
# campaigns; production images do not carry them.
dagger call image --target gigabyte-mj11-ec1-bmc --lab export --path ./out-lab

# cairn closes the host's ways into the BMC when it starts (iLPC2AHB, PCIe, debug
# UART). From power-on until then they are open: a host that is quick enough can
# change the BMC's flash. An image that never closes them, for work on the board
# from its host with tools such as culvert. Whoever controls the host then owns the
# BMC. The names of its files, REVISIONS and the version it reports say openbridges.
dagger call image --target gigabyte-mj11-ec1-bmc --open-bridges export --path ./out-open

# Boot that image in femu (ArthurHeymans/femu) and check the network and the
# store over a reboot. With --lab it is the lab image, which also gets faults
# from the console: contained panics, a stalled supervisor and runtime crashes,
# with a reset after each; the checks of these are in .dagger/smoke.go.
dagger call smoke
```

## Host simulator

`target/sim` runs Cairn on the host, with the services, console and Redfish of
the MJ11 and a fake board (`pkg/redfishbmc/redfishtest`): identity, a DHCP
lease, a few log records, and a chassis whose power you set with `power on|off`.
The store is a scree volume in RAM, so the configuration and the accounts are
gone when it exits. It exists to develop and test what sits on top of the BMC,
such as the Redfish validators and the web UI, without a board.

```bash
go run ./target/sim -admin admin

# or in a container
CAIRN_SIM_ADMIN_PASSWORD=... dagger call sim --password env:CAIRN_SIM_ADMIN_PASSWORD up --ports 8443:8443
```

The console is on the terminal, as on the serial port of the board. HTTPS is
on https://127.0.0.1:8443 (`-listen` changes it) with the post-quantum
certificates of the board, kept in `$XDG_CACHE_HOME/cairn-sim` (`~/.cache/cairn-sim`)
so that a browser exception survives a restart; `-ca-out file` writes them for
clients that verify them. `-admin <name>` creates an Administrator at start,
with the password of `$CAIRN_SIM_ADMIN_PASSWORD` or one typed on the terminal.
Without it the sim behaves like the board: Redfish stays closed until you make
an administrator with `user add`. `reboot` exits the sim.

To build against local checkouts of core and the other modules, make a workspace
(`go work init . ../core ...`); git ignores it.

The web UI is on in the sim and needs its files, see "Build": export them and add
`-tags facetui`, or use the container, which has them.

## Web UI

`webui on` offers facet, the web UI, on the same HTTPS port as Redfish, and
`webui off` and `redfish off` turn off one of the two. The port closes when both are
off, and opens only once an administrator exists and the network has an address.
The web UI is off by default for now.

| Path | Goes to |
|------|---------|
| `/redfish` and below | Redfish, or 404 while it is off |
| `/api` and below | the API of the web UI |
| anything else | the web UI |

While the web UI is off, Redfish answers all paths, as before there was one. While
it is on, port 80 sends browsers to HTTPS. It answers only GET and HEAD that way
and others with 403, so that a script that sends a password in clear text fails.
It takes 2 connections at a time, beside the 24 of the HTTPS port.

The API at `/api/connect` has the login of the web UI so far
(`schema.v1.AuthService`). It has the accounts and sessions of Redfish, but a
session is good only where it was opened, and the API works with Redfish off.

## Passwords that must be changed

Whoever has a password that somebody else set can do nothing before changing it,
over Redfish and the web UI alike, also in sessions that are open when an
Administrator sets `PasswordChangeRequired`. Allowed are:

- Redfish, as DSP0266 13.5.4 asks: log in, read the own account, change its
  password, end own sessions, and what needs no login, such as the service root.
  Anything else is 403 `PasswordChangeRequired`.
- The API of the web UI: log in and out, read the current user, change the
  password, list the single sign-on providers. Anything else is
  `permission_denied`.

## Basic authentication

A password check takes about 2 s on the AST2500. A client with Basic
authentication waits for it once a minute: a right password is taken without
another check for 1 minute from the last one, unless its account changes or is
locked meanwhile (`pkg/accountstore`). Clients that send more than a few
requests should create a session; its token costs nothing to check.

## Sessions

Redfish and the web UI share one table (`core/session`): 32 sessions, 8 per
account. A session ends after the `SessionTimeout` of the SessionService
without use, 30 minutes by default, after 12 h in any case, at a restart, and
when its account is deleted, disabled or gets another password or role. The
session that changes its own password stays.

A login is never refused for want of room. The 9th session of an account ends
the one it has not used for the longest time, so a script that never logs out
should have an account of its own: with that of a person it ends the person's
sessions. When the table is full, the account with the most sessions gives one
up.

## Log

The Redfish log service has the last 256 records of this boot. A quarter of
them is for failed logins, one for what any account can do (logins, ends of
sessions, changes of the own password), one for changes by an Administrator, an
Operator or the console, and one for the system. A kind may use the room that
others leave and loses its oldest records when they need it, so numbers can be
missing in the list; they stay in the order of time.

Logins are not all written one by one. After 4 to one account, or 16 failed
ones from anywhere, the next are counted, and a record says how many there were
after 15 or 5 minutes. An address that an account did not use before is
written at once, for 8 of them. A failed login has the name only if there is
such an account, as people type passwords in the wrong field.

## Accounts after an update

Redfish needs an administrator, which only the serial console can create first:
`user add <name> Administrator`. The accounts of images before the shared
account store (`core/identity`) are not carried over, so after an update from
one of these Redfish stays off until that is done: do not install it remotely
without access to the console. The old accounts stay in the flash, unused,
until the first start with a new administrator, and an earlier image finds
them until then. A password that is changed or deleted is erased from the flash
within about ten minutes, the old accounts too. An image from before the update leaves the new accounts
alone: they are back, also those deleted meanwhile, once the newer one runs.

A right password makes its address known for the account for a week, until a
restart. Others who guess at the name then cannot delay logins from there. One
that is taken without a check, see above, does not count for this.

## Module

```
src.kyanite.computer/cairn
```

No CGo, no external C libraries. Compiles with `GOOS=tamago`; the table in
"Build" has the `GOARCH` of each target.

## Contributing

See the org-wide [CONTRIBUTING guide](https://github.com/kyanitecomputer/.github/blob/main/CONTRIBUTING.md).
Contributions are dual-licensed.

## Security

See the org-wide [SECURITY policy](https://github.com/kyanitecomputer/.github/blob/main/SECURITY.md).

## License

Dual-licensed under either of Apache-2.0 ([LICENSE-APACHE](LICENSE-APACHE)) or
MIT ([LICENSE-MIT](LICENSE-MIT)) at your option.
