# OCP Leopard

The BMC of a server of the Open Compute Project with two Intel Xeon E5 v3 or v4. It is an ASPEED
AST1250, an AST2400 (ARM926EJ-S) without graphics, with a 32 MiB boot flash.
[fstart](https://github.com/fstart-io/fstart) starts it.

**It has never run on the board, only in an emulator.** There it has the serial console (UART5),
Ethernet with DHCP, SSH, Redfish over HTTPS, settings in the flash, and `reboot`.

There is no default password. Create an administrator on the serial console, which opens
Redfish and SSH:

```
user add <name> Administrator
```

- The BMC has no network port of its own. It shares that of the host, over NC-SI.
- The chip has no serial number, so every board starts with the same MAC address.
- The host can reach the memory and the flash of the BMC (CVE-2019-6260). Cairn does not close
  these ways yet, so whoever controls the host owns the BMC.

Not working yet: any hardware management.

Build an image with [`dagger call image`](../../docs/building.md#ocp-leopard), and keep a copy of
the original flash before you write it.
