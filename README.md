<img src="docs/logo.png" alt="The Cairn logo, a stack of blue stones" align="right" width="120">

# Cairn

Cairn is firmware for baseboard management controllers (BMCs), the small computers
that power on, watch and update a server from the inside. It runs directly on the
hardware: one Go program, built with [TamaGo](https://github.com/usbarmory/tamago),
with no Linux, no libc and no C underneath.

It is the management half of [Kyanite](https://github.com/kyanitecomputer).
[Vein](https://github.com/kyanitecomputer/vein), the network OS, is built on the same
[core](https://github.com/kyanitecomputer/core).

> **Experimental.** Cairn boots on real boards and can be tried out, but it can't
> switch a server on yet. Don't put it in charge of a machine you need.

## What works

| | [Gigabyte MJ11-EC1](target/gigabyte-mj11-ec1-bmc/README.md) | [AST2700 DC-SCM EVB](target/ast2700-dcscm-evb/README.md) |
|---|---|---|
| SoC | ASPEED AST2500 | ASPEED AST2700 |
| Serial console | yes | yes |
| Ethernet with DHCP | yes | yes |
| Settings survive a restart | yes | yes |
| Redfish over HTTPS | yes | yes, not yet tried on the board |
| SSH | yes | yes |
| Host power | yes, not yet tried on the board | no |
| Sensors | supply rails, temperatures and the CPU fan, on the console and in Redfish | no |
| Web UI | off by default, little more than signing in | no |
| Firmware update over the network | no | no |

The [OCP Leopard](target/ocp-leopard-bmc/README.md) with an AST2400 and the
[Asus Kommando](target/asus-kommando/README.md) with an AST2600 have only run in an emulator
so far.

A service that panics is restarted on its own, and the watchdog resets the BMC if
the supervisor itself hangs. There is no default password: the network services stay closed
until you create an administrator on the serial console.

## Try it without a board

The simulator runs the services of the MJ11 firmware on your machine, with a fake board
behind them. You need [Dagger](https://dagger.io):

```sh
export CAIRN_SIM_ADMIN_PASSWORD=...
dagger call sim --password env://CAIRN_SIM_ADMIN_PASSWORD up --ports 8443:8443
curl -k -u "admin:$CAIRN_SIM_ADMIN_PASSWORD" https://127.0.0.1:8443/redfish/v1/Systems
```

The last line runs in a second terminal. Cairn only accepts clients with post-quantum
TLS: a current browser, or curl with OpenSSL 3.5 or later.

## Build it

```sh
dagger call build --target gigabyte-mj11-ec1-bmc export --path ./bin   # the ELF
dagger call image --target gigabyte-mj11-ec1-bmc export --path ./out   # a flash image
dagger call smoke                                                      # boot it in an emulator
```

## Documentation

- [Building](docs/building.md): targets, flash images, building against local checkouts
- [Simulator](docs/simulator.md): running Cairn on Linux
- [Redfish](docs/redfish.md): accounts, sessions and the log
- [Architecture](docs/architecture.md): how the code is split, and how to add a board

Cairn succeeds [u-bmc](https://github.com/u-root/u-bmc), which was based on Linux. It is
a new code base for other boards, not an upgrade.

## Contributing

The [contributing guide](https://github.com/kyanitecomputer/.github/blob/main/CONTRIBUTING.md)
applies to all Kyanite repositories. Working with an LLM? [AGENTS.md](AGENTS.md) is written
for it, and [Using LLMs](https://github.com/kyanitecomputer/.github/blob/main/CONTRIBUTING.md#using-llms)
has the rules. Please report vulnerabilities
[in private](https://github.com/kyanitecomputer/.github/blob/main/SECURITY.md).

## License

[Apache-2.0](LICENSE-APACHE) or [MIT](LICENSE-MIT), at your option.
