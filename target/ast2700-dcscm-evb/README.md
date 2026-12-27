# AST2700 DC-SCM EVB

ASPEED's evaluation board for the AST2700 (Cortex-A35, 1 GB DRAM), as a DC-SCM module. The
[BootMCU firmware](https://github.com/kyanitecomputer/mcu-runtime) starts it.

Working: the serial console (UART12), Ethernet with DHCP or a fixed
address, SSH, settings in the flash, the watchdog, and restarts with a record of the last crash.

There is no default password. Create an administrator on the serial console, which opens
Redfish and SSH; SSH lets only administrators in:

```
user add <name> Administrator
```

**This is also needed after an update from an image that accepted `admin`,** or the board cannot
be reached over the network. The SSH and TLS keys of such an image came from a predictable random
number generator. They are deleted once, and the board makes new ones.

Redfish has only been built and started in an emulator without a network so far.

The watchdog, the restart and the crash record have only run in an emulator so far.

Not working yet: any hardware management.

`show state` on the console tells what did not start. A store that cannot be read is left alone;
`store format confirm` erases it.

[Images](../../docs/building.md#ast2700) for this board need prebuilt files from ASPEED.
There are separate ones for A1 and A2 silicon.
