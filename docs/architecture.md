# Architecture

Cairn is split into layers by how widely the code is shared. No layer imports
one above it. Vein has the same split.

| Layer | Holds |
|---|---|
| `target/<board>/` | A `main.go` that says what the board has, and what no other board can use |
| `platform/<chip>/` | What a chip gives to every board with it: console, flash store, network |
| `cairn` (the root) | The BMC itself. `cairn.Main` starts everything in its own order: store, bus, network, Redfish, SSH, console |
| `pkg/` | What all BMC targets share. It knows interfaces, not hardware |
| [`core`](https://github.com/kyanitecomputer/core) | What Cairn and Vein share: supervision, logging, configuration store, network stack, TLS, SSH, accounts |

`target/sim` is the board that isn't one: the wiring of the MJ11 on Linux, see
[Simulator](simulator.md).

## Packages worth knowing

| Package | Purpose |
|---|---|
| `pkg/bmcdev` | The interface a board implements for its chassis, and the types it uses |
| `pkg/bmccmd` | The console: prompt, `show`, `config` and `power`. A board adds its own commands |
| `pkg/config` | Typed configuration on top of core's store |
| `pkg/redfishbmc` | The Redfish resources of a BMC, from data the board provides |
| `pkg/redfishunit` | Accounts, certificates and the HTTPS service around them |
| `pkg/buildinfo` | The source revisions an image was built from |

## Conventions

- **Everything is supervised.** A service implements `core/service.Service` and runs
  under `core/operator`, which contains a panic and restarts the service.
- **Configuration is a struct.** Take the defaults, override fields, normalize. No
  functional options: they allocate, and they hide who owns the memory.
- **Identity lives with the board.** Host name, addresses and drivers come from the
  target. `pkg/` has no hardware detail in it.

## Adding a board

1. Create `target/<board>/main.go`, which fills in a `cairn.Config` and calls `cairn.Main`.
   The [AST2700 board](../target/ast2700-dcscm-evb/main.go) shows how. The MJ11 still starts its services by
   hand and is being moved over.
2. If its chip is new, implement `cairn.Platform` in `platform/<chip>/`.
3. Add it to `targets` in `.dagger/main.go`, with its GOARCH, link address and tags.

A part that is left out of the config is not there: no service, no command, no Redfish resource.
A board never brings its own console, SSH or web server. If something is missing in the shared code,
that is worth an issue.
