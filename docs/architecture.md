# Architecture

Cairn is split into three layers by how widely the code is shared. No layer imports
one above it. Vein has the same split.

| Layer | Holds |
|---|---|
| `target/<board>/` | Everything specific to one board: the entry point, bring-up, drivers, flash layout |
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

1. Create `target/<board>/` with a `main.go` that assembles its services through
   `core/operator`. The MJ11 is the most complete example.
2. Implement `pkg/bmcdev.Chassis` for it.
3. Add it to `targets` in `.dagger/main.go`, with its GOARCH, link address and tags.

`pkg/` and `core` should need no change. If they do, that is worth an issue.
