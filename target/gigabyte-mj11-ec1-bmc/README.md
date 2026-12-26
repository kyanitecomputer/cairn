# Gigabyte MJ11-EC1

The BMC of a small AMD EPYC 3000 server board, and the first server that Cairn runs
on. The BMC is an ASPEED AST2500 (ARM1176JZ-S) with a 64 MiB boot flash.
[fstart](https://github.com/fstart-io/fstart) starts it.

Working: the serial console (UART5), the dedicated network port, Redfish over HTTPS,
accounts and settings in the flash, a log of the current boot, supply rails and the CPU
fan, and the power state of the host.

Not working yet:

- Switching the host on or off, and controlling the fans.
- Updating over the network. You need a flash programmer or the vendor's firmware to
  install an image, and to go back.
- Keeping the host out from the first moment. Cairn closes the bridges of the AST2500
  (CVE-2019-6260) when it starts. In the seconds before that, software on the host can
  reach the BMC's memory and flash.

Build an image with [`dagger call image`](../../docs/building.md#mj11-ec1), and keep a copy
of the original flash before you write it.

## On the console

`help` lists the commands. The first one you need is `user add <name> Administrator`,
which [turns Redfish on](../../docs/redfish.md). Some help with testing the board:

| Command | What it does |
|---|---|
| `wdt` | Shows the watchdog and what feeds it |
| `rng` | Shows the state of the hardware random number generator behind `crypto/rand` |
| `irq test` | Raises an interrupt and times its handler |
| `sleep <ms>` | Waits, then shows how long the CPU was idle |
