# AST2700 DC-SCM EVB

ASPEED's evaluation board for the AST2700 (Cortex-A35, 1 GB DRAM), as a DC-SCM module. The
[BootMCU firmware](https://github.com/kyanitecomputer/mcu-runtime) starts it.

Working: the serial console (UART12), Ethernet with DHCP, SSH, and settings in the flash.

**SSH and the web UI accept `admin` with the password `admin`.** Only connect the board to a
network you trust.

Not working yet: Redfish and any hardware management. The chassis driver is a stub.

[Images](../../docs/building.md#ast2700) for this board need prebuilt files from ASPEED.
There are separate ones for A1 and A2 silicon.
