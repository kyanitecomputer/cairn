# Gigabyte MJ11-EC1

The BMC of a small AMD EPYC 3000 server board, and the first server that Cairn runs
on. The BMC is an ASPEED AST2500 (ARM1176JZ-S) with a 64 MiB boot flash.
[fstart](https://github.com/fstart-io/fstart) starts it.

Working: the serial console (UART5), the dedicated network port, SSH, Redfish over HTTPS,
accounts and settings in the flash, a log of the current boot, supply rails, temperatures
and the CPU fan, the power of the host, and the LEDs.

Not working yet:

- Controlling the fans. They run at full speed.
- Updating over the network. You need a flash programmer or the vendor's firmware to
  install an image, and to go back.
- Keeping the host out from the first moment. Cairn closes the bridges of the AST2500
  (CVE-2019-6260) when it starts. In the seconds before that, software on the host can
  reach the BMC's memory and flash.

Build an image with [`dagger call image`](../../docs/building.md#mj11-ec1), and keep a copy
of the original flash before you write it.

## LEDs

| LED | What it tells |
|---|---|
| Heartbeat | Blinks as long as the BMC works |
| ID | Lit by the ID button, `identify` or Redfish, to find the machine |
| Status, green | The host is on |
| Status, amber | Lit for a warning, blinks if something is critical: a sensor beyond its limits, a part of the BMC that does not work, or a host that does not react |

## The console of the host

The BMC listens to COM1 of the host, and `ssh -p 2200` shows it and types on it. The header on the
board always has the output. It has no input while somebody types over SSH.

Without a console on COM1 in its BIOS and its operating system (`console=ttyS0,115200`) the host prints
nothing there.

## On the console

`help` lists the commands. The first one you need is `user add <name> Administrator`,
which turns on SSH and [Redfish](../../docs/redfish.md). Some help with testing the board:

| Command | What it does |
|---|---|
| `power` | Switches the host on and off, resets it, or sends it an NMI. The buttons of the front panel keep working |
| `config set panel_buttons disabled` | Turns the buttons of the front panel off, from the next start of the BMC on. While the BMC starts they still work |
| `identify` | Lights the ID LED, like the ID button |
| `show hostlog` | Shows the last output of the host |
| `show state` | Shows whether the BMC is fine, and what is not |
| `wdt` | Shows the watchdog and what feeds it |
| `rng` | Shows the state of the hardware random number generator behind `crypto/rand` |
