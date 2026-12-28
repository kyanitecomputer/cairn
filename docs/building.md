# Building

[Dagger](https://dagger.io) is the only build interface. It fetches the TamaGo
compiler, the TamaGo fork with ASPEED support (`aspeed-next`) and the other Kyanite
modules from public GitHub, so you need no toolchain and no other checkouts.

```sh
dagger call build export --path ./bin   # AST2700 DC-SCM EVB, bin/cairn.elf
dagger call build --target gigabyte-mj11-ec1-bmc export --path ./bin
dagger call test                        # unit tests on the host
dagger call ci                          # everything CI runs
```

| Target | SoC | GOARCH | Boot firmware |
|--------|-----|--------|---------------|
| `ast2700-dcscm-evb` | AST2700 (Cortex-A35) | `arm64` | BootMCU ([mcu-runtime](https://github.com/kyanitecomputer/mcu-runtime)) |
| `gigabyte-mj11-ec1-bmc` | AST2500 (ARM1176JZ-S) | `arm`, `GOARM=6,softfloat` | [fstart](https://github.com/fstart-io/fstart) |
| `asus-kommando` | AST2600 (Cortex-A7) | `arm`, `GOARM=7,softfloat` | fstart, a branch for now |
| `ocp-leopard-bmc` | AST2400 (ARM926EJ-S) | `arm`, `GOARM=5` | fstart |

The AST2500 needs `softfloat` because the ARM1176JZ-S has no VFP unit. It can use
ARMv6 because TamaGo enables the MMU and the caches, which LDREX and STREX need.

## Local checkouts

Every source has a flag that takes a directory instead, for example
`--core ../core` or `--tamago ../tamago`.

A plain `go build` or `go run` takes the modules at the versions of `go.mod`. To use
checkouts instead, make a workspace (`go work init . ../core ...`); git ignores it.

An image records the commits it was built from (`pkg/buildinfo`) and prints them at
boot. A local checkout shows up as `local`. Pass `--revision $(git rev-parse HEAD)`
to record Cairn's own commit. The MJ11 image directory also has a `REVISIONS` file,
which includes fstart.

## Web UI

[facet](https://github.com/kyanitecomputer/facet) is embedded by builds with the
`facetui` tag, such as the MJ11 image. Dagger builds it from the commit in `facetRef`
(`.dagger/main.go`), or from `--facet <dir>`. For a build without Dagger, export it first:

```sh
dagger call facet export --path pkg/facetui/build
```

## Flash images

### MJ11-EC1

```sh
dagger call image --target gigabyte-mj11-ec1-bmc export --path ./out
```

This gives the whole 64 MiB CE0 flash: fstart with Cairn as its payload. It is signed
with a key made up during the build, so it is for development only.

`--lab` adds the `fault` command, which makes the BMC crash or hang on purpose.
Production images don't carry it.

```sh
dagger call image --target gigabyte-mj11-ec1-bmc --lab export --path ./out-lab
```

`--open-bridges` leaves the host its ways into the BMC, for work on the board with tools
such as culvert. Whoever controls the host then owns the BMC. The file names, `REVISIONS`
and the version it reports say `openbridges`.

`dagger call smoke` boots the image in [femu](https://github.com/ArthurHeymans/femu)
and checks the network and the store over a reboot. With `--lab` it also injects
faults from the console: contained panics, a stalled supervisor and runtime crashes,
with a reset after each. The checks are in `.dagger/smoke.go`.

`dagger call smoke --target ast2700-dcscm-evb` does the same for the AST2700. It needs
no files from the vendor: femu does not run them, so it gets stand-ins. With
`--target ocp-leopard-bmc` it does so for the AST2400, and with `--target asus-kommando`
for the AST2600.

### OCP Leopard

```sh
dagger call image --target ocp-leopard-bmc export --path ./out
```

This gives the whole 32 MiB flash, for development only like the image of the MJ11.

### Asus Kommando

```sh
dagger call image --target asus-kommando export --path ./out
```

This gives the whole 64 MiB flash, for development only like the image of the MJ11.

### AST2700

```sh
# A1 silicon: reproducible, in the container
dagger call image --bmc-pb ../bmc-pb --silicon a1 export --path ./out

# A2 silicon: on the host
CPTRA_IMGTOOL=../cptra_imgtool PREBUILT=/path/to/a2-prebuilts \
    tools/a2/gen-a2-image.sh
```

Both need prebuilt files from the vendor that we can't redistribute: Caliptra
firmware, DDR training and DisplayPort firmware. The A2 image also has a manifest
signed with the vendor's `cptra_imgtool`, which can't be reproduced in a container.
