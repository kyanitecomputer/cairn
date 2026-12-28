# Asus Kommando

A BMC on a PCIe card, for a server or PC without one. It is an ASPEED AST2600 (Cortex-A7) with
1 GiB of memory, a 64 MiB boot flash and a gigabit port.
[fstart](https://github.com/fstart-io/fstart) starts it.

**It has never run on the card, only in an emulator.** There it has the serial console (UART5),
Ethernet with DHCP, SSH, Redfish over HTTPS, settings in the flash, and `reboot`.

There is no default password. Create an administrator on the serial console, which opens
Redfish and SSH:

```
user add <name> Administrator
```

- Every card starts with the same MAC address, as it is not known where the card keeps its own.
- The driver of the Ethernet PHY uses only the standard registers.
- The host can reach the memory and the flash of the BMC over PCIe (CVE-2019-6260). Cairn does
  not close these ways yet, so whoever controls the host owns the BMC.

Not working yet: any hardware management.

Build an image with [`dagger call image`](../../docs/building.md#asus-kommando), and keep a copy
of the original flash before you write it.
