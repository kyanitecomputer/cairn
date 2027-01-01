# Redfish: accounts, sessions and the log

Redfish is off until there is an administrator, and only the serial console can create
the first one:

```
user add <name> Administrator
```

Clients need TLS 1.3 with a hybrid post-quantum key exchange. Current browsers have it, and
curl does with OpenSSL 3.5 or later.

## Logging in

A password check takes about 2 s on the AST2500. With Basic authentication a client
pays that at most once a minute: a right password is accepted without another check
for a minute, unless the account changes or is locked meanwhile (`pkg/accountstore`).
Clients that send more than a few requests should create a session. Checking its token
costs nothing.

A right password also makes its address known for that account, for a week or until a
restart. Others who guess at the name can't delay logins from there.

## Sessions

Redfish and the web UI share one table (`core/session`) with 32 sessions, 8 per
account. A session ends

- after the `SessionTimeout` of the SessionService without use, 30 minutes by default,
- after 12 hours in any case,
- at a restart,
- when its account is deleted, disabled, or gets another password or role. The session
  that changes its own password stays.

A login is never refused for lack of room. The 9th session of an account ends the one it
has not used for the longest time, so give a script that never logs out an account of
its own. When the whole table is full, the account with the most sessions gives one up.

## Power of the host

`ComputerSystem.Reset` lists what the board can do in `ResetType@Redfish.AllowableValues`. On a board
that only watches its host, the action is not there.

| ResetType | What happens |
|---|---|
| `On` | presses the power button |
| `GracefulShutdown` | asks the operating system to shut down. It is never turned into a `ForceOff` |
| `ForceOff` | holds the power button until the power is gone |
| `ForceRestart` | presses the reset button |
| `PowerCycle` | `ForceOff`, a pause, `On` |
| `Nmi` | asks the operating system for a crash dump, if it is set up for that |

The answer comes when the request was accepted. How it ends is in `PowerState` and in the log. While
another action runs, the answer is 503, except for a `ForceOff` during a shutdown. It is 409 if the
action needs a host that is on.

### After a power loss

`PowerRestorePolicy` of the system says what happens to the host when the power comes back. On the console it
is `config set power_restore`.

| PowerRestorePolicy | Console | What happens |
|---|---|---|
| `AlwaysOff` | `always-off` | nothing, as from the factory: the setting in the host's BIOS decides |
| `AlwaysOn` | `always-on` | Cairn switches the host on |
| `LastState` | `last-state` | Cairn switches the host on if it was on before |

Set the BIOS to stay off, or the host starts without asking Cairn. Cairn waits until the host has been off for
10 s, and then for `PowerOnDelaySeconds` (`power_on_delay`, up to 600) and a random time of up to as much
again, so that the machines of a rack do not all start at once. A restart of the BMC alone never touches the
host.

## The console of the host

`SerialConsole` of the system says that the serial console of the host is on port 2200 over SSH, for
administrators:

```sh
ssh -p 2200 admin@<address of the BMC>
```

It starts with the last output. The first session types, and the others watch. `~.` at the start of a line
ends a session. What the host prints is never in the log of the BMC.

## Finding the machine

`LocationIndicatorActive` of the chassis and of the system is the location LED. It can be changed, and
so can the button at the LED and `identify` on the console. The property is only there if the board has
the LED. It is off after a restart of the BMC.

## Sensors and health

Every sensor of the board is in the `Sensors` of the chassis, with its limits, and every fan with a
tachometer in the `Fans` of the thermal subsystem. A sensor that can't be read is
`UnavailableOffline` and has no `Reading`. One that has a value but no `Health` is not judged: it has
no limits, or they don't apply while the host is off.

The health of the chassis is that of its worst sensor, and one that can't be read counts as a
warning, unless it belongs to the host and that is off. The health of the manager is that of the BMC itself, as in `show state`.

## The log

The log service has the last 256 records of this boot. They are shared between four
kinds, with a quarter reserved for each, so that a flood of one can't push out the rest:

1. failed logins
2. what any account can do: logins, ends of sessions, changes of the own password
3. changes by an Administrator, an Operator or the console
4. the system

A kind may use room the others leave, and loses its oldest records when they need it
back. Numbers can therefore be missing in the list, but the order is always that of time.

Repeated logins are counted, not written one by one: after 4 to one account, or 16
failed ones from anywhere, a single record says how many followed, after 15 or 5
minutes. An address that is new for an account is written at once, for up to 8 of them.
A failed login shows the name only if such an account exists, because people type
passwords in the wrong field.

## Updating from an image before the shared account store

Accounts from images that did not have `core/identity` yet are not carried over.
**Redfish stays off after such an update until you create an administrator on the serial
console, so don't install it remotely without access to one.**

The old accounts stay in the flash, unused, until the first start with a new
administrator. An earlier image finds them until then. It leaves the new accounts alone:
they are back once the newer image runs, including those deleted meanwhile.

A password that is changed or deleted is erased from the flash within about ten minutes,
the old accounts too.

## Web UI

`webui on` offers facet on the same HTTPS port, and `webui off` and `redfish off` turn off
one of the two. The port closes when both are off. The web UI is off by default.

| Path | Goes to |
|---|---|
| `/redfish` and below | Redfish, or 404 while it is off |
| `/api` and below | the API of the web UI |
| anything else | the web UI |

While the web UI is on, port 80 sends browsers to HTTPS. It answers only GET and HEAD that
way, so that a script that sends a password in clear text fails.

The API at `/api/connect` has only the login so far (`schema.v1.AuthService`). It uses the
accounts and sessions of Redfish, but a session is good only where it was opened, and the
API works with Redfish off.

## Passwords that must be changed

Whoever has a password that somebody else set can do nothing before changing it, over
Redfish and the web UI alike, also in sessions that are open when an Administrator sets
`PasswordChangeRequired`. Allowed are:

- Redfish, as DSP0266 13.5.4 asks: log in, read the own account, change its password, end
  own sessions, and what needs no login, such as the service root. Anything else is 403
  `PasswordChangeRequired`.
- The API of the web UI: log in and out, read the current user, change the password, list
  the single sign-on providers. Anything else is `permission_denied`.
