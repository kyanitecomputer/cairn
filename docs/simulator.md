# Simulator

`target/sim` runs Cairn on Linux. It is a board like the others, with a config for the
package `cairn`. Its parts are fake (`pkg/redfishbmc/redfishtest`): an identity, a DHCP lease,
and a host that does what its power button says, see `power`. SSH is off. Use it to develop what
sits on top of the BMC, such as a Redfish client or the web UI.

```sh
# in a container
CAIRN_SIM_ADMIN_PASSWORD=... dagger call sim --password env://CAIRN_SIM_ADMIN_PASSWORD up --ports 8443:8443

# or directly
go run ./target/sim -admin admin
```

The console is on the terminal, as it would be on the board's serial port. `reboot`
exits. HTTPS is on <https://127.0.0.1:8443>.

| Flag | Effect |
|---|---|
| `-admin <name>` | Create an Administrator at start. The password comes from `$CAIRN_SIM_ADMIN_PASSWORD`, or is asked for |
| `-listen <address>` | Serve HTTPS somewhere else |
| `-allow-classical` | Also accept clients without post-quantum key exchange, which are refused otherwise |
| `-ca-out <file>` | Write the certificates for clients that verify them |

Without `-admin` the simulator behaves like the board: Redfish stays closed until you
create an administrator with `user add`.

Accounts and settings live in RAM and are gone when it exits. The certificates are kept
in `$XDG_CACHE_HOME/cairn-sim` (`~/.cache/cairn-sim`), so a browser exception survives.

The web UI needs its files: export them as in [Building](building.md#web-ui) and add
`-tags facetui`, or use the container, which has them.
