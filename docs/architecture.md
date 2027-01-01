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

`target/sim` is the board that isn't one: Cairn on Linux with fake parts, see
[Simulator](simulator.md).

## Packages worth knowing

| Package | Purpose |
|---|---|
| `pkg/hostpower` | The one owner of the power of the host. It follows the power good input and presses the buttons through the driver of the board |
| `pkg/bmcdev` | The words for the power of the host that its owner and the clients share |
| `pkg/bmccmd` | The console: prompt, `show`, `config` and `power`. A board adds its own commands |
| `pkg/panel` | The buttons of the front panel, between a finger and the host: it takes them over from the hardware once the BMC is healthy, and gives them back when something fails |
| `pkg/indicator` | The LEDs of the enclosure and the location button |
| `pkg/hostconsole` | The one owner of the serial console of the host. It keeps the last output and decides who types |
| `pkg/consolebus` | That console on the internal bus |
| `pkg/hostssh` | That console on the terminal of an SSH session |
| `pkg/restore` | Switches the host on after a power loss, if the setting says so |
| `pkg/busview` | The internal bus: what the services publish, and the view of it that Redfish and the console have |
| `pkg/config` | Typed configuration on top of core's store |
| `pkg/redfishbmc` | The Redfish resources of a BMC, from data the board provides |
| `pkg/redfishunit` | Accounts, certificates and the HTTPS service around them |
| `pkg/buildinfo` | The source revisions an image was built from |

## Conventions

- **Everything is supervised.** A service implements `core/service.Service` and runs
  under `core/operator`, which contains a panic and restarts the service.
- **Configuration is a struct.** Take the defaults, override fields, normalize. No
  functional options: they allocate, and they hide who owns the memory.
- **Services talk over the internal bus.** Each one owns its state, and whoever shows it or asks
  for an action does that over NATS (`core/mgmt`), each with only the rights it needs. So there is one
  way for everything, and another BMC can use it later. A test keeps the clients from importing the
  owners. What happens inside a service, such as a fan loop, does not depend on the bus, and the
  BMC can still be restarted without it.
- **Identity lives with the board.** Host name, addresses and drivers come from the
  target. `pkg/` has no hardware detail in it.

## Adding a board

1. Create `target/<board>/main.go`, which fills in a `cairn.Config` and calls `cairn.Main`.
   The [MJ11-EC1](../target/gigabyte-mj11-ec1-bmc/main.go) has most parts,
   the [AST2700 board](../target/ast2700-dcscm-evb/main.go) few.
2. If its chip is new, implement `cairn.Platform` in `platform/<chip>/`.
3. Add it to `targets` in `.dagger/main.go`, with its GOARCH, link address and tags.

A part that is left out of the config is not there: no service, no command, no Redfish resource.
A board never brings its own console, SSH or web server. If something is missing in the shared code,
that is worth an issue.
