# Use IPMI over LAN

A node can answer IPMI over LAN beside Redfish. The two are views of one machine and one controller: what a client does
over one, the other shows. IPMI holds no state of the machine, but it has sessions of its own, and it can be wrong: it
may hang, crash, show what was true a while ago, or say that something was done that was not.

If you test a tool that talks IPMI, read on as far as [Break it](#break-it). If you write the files of a platform, read
[State it for a platform](#state-it-for-a-platform) too. [How each part behaves](#how-each-part-behaves) is to look
things up in, and [roost.md][roost: roost.md#ipmi] has every key.

- [Start a node that serves it](#start-a-node-that-serves-it)
- [What it does by default](#what-it-does-by-default)
- [What it answers](#what-it-answers)
- [What it does not do](#what-it-does-not-do)
- [Break it](#break-it)
- [State it for a platform](#state-it-for-a-platform)
- [How each part behaves](#how-each-part-behaves): [accounts](#accounts), [the channel](#the-channel), [power, resets
  and the identify light](#power-resets-and-the-identify-light), [the boot flags](#the-boot-flags), [the LAN
  configuration](#the-lan-configuration), [sensors](#sensors), [FRU devices](#fru-devices), [the event
  log](#the-event-log), [the clock and NTP](#the-clock-and-ntp), [serial over LAN](#serial-over-lan), [a vendor's
  commands](#a-vendors-commands)

## Start a node that serves it

A node serves IPMI where the platform tree it models says so, by an `ipmi` block in the BMC's controller set. `ipmi: {}`
is enough. A replay of a capture without a tree serves none. In the test roost, four platforms have it:

| Platform | What to use it for |
|---|---|
| `stored` | the defaults, with an event log, a clock, NTP and serial over LAN; it has no boot flags, as its Redfish has no boot override to write |
| `counted` | sensors, FRU devices, vendor commands and a family that states nearly every key otherwise: IPMI has users of its own, the channel is number 8 and stops at the operator's level, and the refusals have other codes |
| `desync` | the boot flags, and a controller that may lose a power-on |
| `surface` | a Redfish service that hangs under load, to recover over IPMI |

You need an accounts file and a token, as for [any node](serve.md#what-a-node-needs):

```
(umask 077; echo 'admin:example-password-1:Administrator' > accounts)
export TYTO_ADMIN_TOKEN=$(head -c 24 /dev/urandom | base64)
tyto serve --roost testing/roost --platform stored --accounts accounts \
    --addr 127.0.0.1:8443 --admin-addr 127.0.0.1:9443 --ipmi-addr 127.0.0.1:8623
```

It prints its three addresses. The last is a UDP port:

```
redfish 127.0.0.1:8443
admin 127.0.0.1:9443
ipmi 127.0.0.1:8623
```

Without `--ipmi-addr` it is port 8623 on every interface. IPMI's own port is 623, so name the port to your client. Log
in with the account of the file. With ipmitool:

```
ipmitool -I lanplus -C 17 -H 127.0.0.1 -p 8623 -U admin -P example-password-1 session info active
ipmitool -I lanplus -C 17 -H 127.0.0.1 -p 8623 -U admin -P example-password-1 chassis power status
```

`-I lanplus` is IPMI 2.0, the only kind of session there is here, and `-C` names the cipher suite, 3 or 17 by default.
On `counted` add `-L OPERATOR`, as a login there may not be an administrator's.

With a client in Go, here [go-ipmi](https://github.com/bougou/go-ipmi):

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/bougou/go-ipmi/pkg/client"
)

func main() {
	ctx := context.Background()
	c, err := client.NewClient("127.0.0.1", 8623, "admin", "example-password-1")
	if err != nil {
		log.Fatal(err)
	}
	if err := c.WithCipherSuiteID(17).Connect20(ctx); err != nil {
		log.Fatal(err)
	}
	defer c.Close(ctx)
	status, err := c.GetChassisStatus(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("power on:", status.PowerIsOn)
}
```

It prints `power on: true`. The examples below use the [operator API](operator.md) as well, and these names:

```
R=https://127.0.0.1:8443
O=http://127.0.0.1:9443/admin/v1
AUTH="Authorization: Bearer $TYTO_ADMIN_TOKEN"
```

Three things to know before a test surprises you:

- **A session times out on the node's clock**, after a minute without a packet by default. A `clock-advance` of a minute
  or more ends it.
- **Behind a port mapping**, publish the port under the number that the node is bound to. Serial over LAN tells its
  client that number.
- **On macOS and the BSDs** an answer on every interface leaves from the address that the route chooses, so a client
  that asks at a second address of the machine may get none. Name that address in `--ipmi-addr`. On Linux an answer
  leaves from the address that was asked.

Several nodes in one process, by `--count`, take the ports that follow.

## What it does by default

Where the platform states nothing, a node does what is in the middle column. The status lists each of these values: as
`provisional` where it is tyto's default, so a guess for your machine, as `manual` where the platform states it, and as
`client` where a client set it. A default follows what a public open-source BMC does, also where the IPMI specification asks
otherwise.

A key of the *family* says how its controllers answer, and one of the *set* how this controller is set up. Each links to
the reference.

| | By default | To have it otherwise |
|---|---|---|
| On or off | on for good | set: [`enabledAt`][roost: roost.md#ipmi-1], a Redfish property that switches it |
| Users | the accounts of Redfish | family: [`users`][roost: roost.md#a-user-table-of-its-own], a table of their own |
| Levels | `Administrator`, `Operator` and `ReadOnly` have those of an administrator, an operator and a user; any other role has no access | family: [`roles`][roost: roost.md#ipmi] |
| Channel | number 1, up to an administrator | set: [`channel`][roost: roost.md#ipmi-1] |
| Sessions | 15 at once; a minute idle | family: [`sessions`][roost: roost.md#ipmi] |
| Lockout | a login over IPMI does not count for it; an account that is locked cannot log in | family: [`lockout`][roost: roost.md#ipmi], and `badPasswords` to have the LAN configuration tell of it |
| A user there is not | told apart from a wrong password | family: [`hideUsers`][roost: roost.md#ipmi] |
| Cipher suites | 3 and 17, for every level | family: [`cipherSuites`][roost: roost.md#ipmi] |
| Levels of the suites | told, and a client may set them, but no login is held to them | family: [`suiteLimits`][roost: roost.md#ipmi] |
| Device ID | zeros, and the version of the controller's firmware | family: [`device`, `version`][roost: roost.md#ipmi]; set: [`firmware`][roost: roost.md#ipmi-1] |
| Warm Reset | not served | family: [`warmReset`][roost: roost.md#ipmi] |
| Chassis controls | each does the act of its name | set: [`control`][roost: roost.md#ipmi-1] |
| Identify | Get Chassis Status alone shows it | set: [`identify`][roost: roost.md#ipmi-1], a Redfish property |
| Power restore policy | unknown | set: [`restorePolicyAt`][roost: roost.md#ipmi-1], a Redfish property |
| Boot flags | the boot override of Redfish, where the set has the [`boot-override`][roost: capabilities.md#boot-override] capability, and none elsewhere; they stay until a boot takes them | set: [`boot`][roost: roost.md#ipmi-1]; family: [`bootFlagsExpire`, `unservedBootOptions`][roost: roost.md#ipmi] |
| LAN settings | what Redfish shows of the manager's first interface; none can be set | set: [`lan`][roost: roost.md#ipmi-1] |
| Sensors | none: an empty repository | set: [`sdr`][roost: roost.md#sensor-data-records]; family: [`invalidSensor`][roost: roost.md#ipmi] |
| FRU devices | none | set: [`fru`][roost: roost.md#fru-inventory-devices]; family: [`fruRead`][roost: roost.md#ipmi] |
| Event log | none: its commands are not served | set: [`sel`][roost: roost.md#the-system-event-log]; family: [`selAddsDropped`, `selReadsWhole`][roost: roost.md#ipmi] |
| Clock and NTP | with an event log, Set SEL Time sets the clock; NTP is off | set: [`clockAt`, `ntpAt`][roost: roost.md#the-system-event-log] of `sel` |
| Serial over LAN | none: its commands are not served | set: [`sol`][roost: roost.md#serial-over-lan]; family: [`solNotices`][roost: roost.md#ipmi] |
| Vendor commands | none | family: [`oem`][roost: roost.md#oem-commands] |
| Refusals | the codes of the IPMI specification | family: [`statuses`, `codes`, `commandLevels`][roost: roost.md#ipmi] |
| A life of its own | always up with its controller | set: [`surface-life`][roost: capabilities.md#surface-life] with `ipmi` |

## What it answers

The network function (NetFn) and the number are in hexadecimal, and the level is the lowest that a session needs. A
session starts at the level of a user, or lower where its login is for less, and Set Session Privilege Level raises it,
up to what the login asked for. Most clients do that by themselves. A family may have another level for a command, by
`commandLevels`.

| NetFn | Number | Command | Level |
|---|---|---|---|
| 06 | 38 | Get Channel Authentication Capabilities | none, before a login |
| 06 | 54 | Get Channel Cipher Suites | none, before a login |
| 06 | 3B | Set Session Privilege Level | user |
| 06 | 3C | Close Session | callback; administrator for another session |
| 06 | 3D | Get Session Info | user |
| 06 | 01 | Get Device ID | user |
| 06 | 02, 03 | [Cold Reset](#power-resets-and-the-identify-light), Warm Reset where the family states it | administrator |
| 06 | 25 | Get Watchdog Timer | user |
| 06 | 40 | Set [Channel](#the-channel) Access | administrator |
| 06 | 41, 42 | Get Channel Access, Get Channel Info | user |
| 06 | 43, 45, 47 | Set [User](#accounts) Access, Set User Name, Set User Password | administrator |
| 06 | 44, 46 | Get User Access, Get User Name | operator |
| 00 | 01 | Get [Chassis](#power-resets-and-the-identify-light) Status | user |
| 00 | 02, 04 | Chassis Control, Chassis Identify | operator |
| 00 | 08, 09 | Set and Get [System Boot Options](#the-boot-flags) | operator |
| 04 | 23, 25, 27, 2D | Get [Sensor](#sensors) Reading Factors, Hysteresis, Thresholds, Reading | user |
| 0A | 10, 11 | Get [FRU](#fru-devices) Inventory Area Info, Read FRU Data | user |
| 0A | 20, 22, 23 | Get SDR Repository Info, Reserve SDR Repository, Get SDR | user |
| 0C | 01 | Set [LAN Configuration](#the-lan-configuration) Parameters | administrator |
| 0C | 02 | Get LAN Configuration Parameters | operator |

Where the set has an [event log](#the-event-log):

| NetFn | Number | Command | Level |
|---|---|---|---|
| 0A | 40, 42, 43, 48 | Get SEL Info, Reserve SEL, Get SEL Entry, Get SEL Time | user |
| 0A | 44, 47, 49 | Add SEL Entry, Clear SEL, Set SEL Time | operator |

Where it has [serial over LAN](#serial-over-lan):

| NetFn | Number | Command | Level |
|---|---|---|---|
| 06 | 48 | Activate Payload | the one that the set states, a user's by default |
| 06 | 49, 4A, 4B | Deactivate Payload, Get Payload Activation Status, Get Payload Instance Info | user |
| 06 | 4C | Set User Payload Access | administrator |
| 06 | 4D | Get User Payload Access | operator |
| 06 | 4E, 4F | Get Channel Payload Support, Get Channel Payload Version | user |
| 0C | 21 | Set SOL Configuration Parameters | administrator |
| 0C | 22 | Get SOL Configuration Parameters | user |

A [vendor's commands](#a-vendors-commands), under functions 2C, 2E and 30 to 3E, are those that the family states. Any
other command has the family's code for `unserved`, C1h by default. An ASF ping is answered too.

A write or a control is refused as Redfish refuses the same: with the family's code for `state`, D5h by default, where
the machine or a lockdown does not let it, and with the one for `busy`, C0h by default, while an update locks the
controller's writes. A write of an account does not wait for an update.

## What it does not do

- **Cipher suites with xRC4, or with the MD5-128 integrity**: 4, 5, 9 to 14, 18 and 19. A login with one is refused as with a
  suite that is not offered.
- **IPMI 1.5 sessions.** They are dropped without an answer. What a client asks before it logs in is answered in the 1.5
  framing too.
- **A BMC key** (Kg), the second secret of a login. Leave it empty in your client: a login with one fails.
- **Broadcasts and bridging.** A message for any address but 20h, the controller's own, is dropped. Send Message and its
  kin are not served, so nothing behind the controller can be reached through it.
- **The interfaces within a machine**: KCS, SMIC, BT, SSIF, IPMB and the serial ones. There is only the LAN.
- **Alerts and event filters.** No trap is ever sent, and the PEF commands are not served.
- **A watchdog.** Get Watchdog Timer tells of one that is stopped, and none can be set.
- **Changes of what a machine is.** Writes of FRU data and of sensor records are not served.
- **Other commands that some tools ask for**, all answered with C1h by default: Get System GUID (the GUID in a login is
  zeros), Get Self Test Results, Get POH Counter, Get System Restart Cause, Set Power Restore Policy, Get Sensor Event
  Status, Suspend/Resume Payload Encryption.
- **IPv6 settings** in the LAN configuration, and a limit on the sessions of one user, which Set User Access refuses.
- **Redfish credentials** given out over IPMI, whatever a family states.

### What a node does without

A family says what its controller does, which may be more than that. A client that asks for none of it sees no difference, so
the node starts, does without, and says so: on standard error as `tyto serve` starts, in the status's
[`warnings`](serve.md#read-the-runs-validity), and in the report of [`tyto roost
check`](../reference/roost-check.md#output-and-exit-codes).

| The family states | The node |
|---|---|
| in `cipherSuites`, a suite that is not served | offers the others, and counts and lists those alone |
| `legacySessions: true` | tells a client that it has sessions of IPMI 2.0 only |
| `sdrs: true` | leaves the bit for device SDRs clear in Get Device ID |

```
tyto serve: families/<family>.yaml states cipher suite 4 in its profile at /ipmi/cipherSuites/value/1/id, which tyto does not serve, so the node does not offer it
```

The pointer is within the profile: the `defaults` of the family or the `profile` of an image. A family whose suites are all of
the kind that is not served is refused, by the check and at a start, since no client could log in. A level that `commandLevels`
gives a command that is not served changes nothing, and nor does a boot option of `unservedBootOptions` that the node never
has: the command and the option are refused either way.

## Break it

### Faults

A fault changes how the node answers a request that matches it. The kinds that begin with `ipmi-` are of IPMI, and
neither surface meets the faults of the other. This one loses the answer of the next Get Chassis Status, NetFn 0 and
command 1:

```
curl -s -H "$AUTH" -d '{"kind": "ipmi-drop", "netFn": 0, "command": 1, "count": 1}' $O/protocol/faults/add
```

| Kind | What it does | Is the command carried out? |
|---|---|---|
| `ipmi-latency` | has the request wait for `delay` on the node's clock | after the wait, as its session, its level and the surface are then |
| `ipmi-drop` | loses the answer | yes |
| `ipmi-code` | answers with the completion code `code` and no data | no, and no privilege level is asked of the session |
| `ipmi-truncate` | cuts the answer after `bytes` of data, 0 by default, or before its last byte where it has no more; one without data loses its completion code. The packet and its checksums are right for what is left | yes |
| `ipmi-expire` | ends the session the request came in, which gets no answer | no |

`netFn` and `command` are plain numbers in JSON, so decimal: Get Session Info is 6 and 61. `netFn` alone matches each
command of the function, and with neither every request matches. `count`, `probability` and `window` are as for [any
fault](test-a-tool.md#4-break-the-protocol). On a node whose platform serves no IPMI at any of its bundles, adding one
is a 400.

What a fault matches:

- A request, in a session or out of one; for `ipmi-expire` in a session alone, and one outside uses none of its `count`.
- Not the messages that open a session (Open Session and RAKP), nor a ping, nor a packet of serial over LAN.
- The commands that your client sends by itself too, as Get Channel Authentication Capabilities and Set Session
  Privilege Level. So give the fault the `netFn` and the `command` that it is for.

What becomes of a request that waits:

- A `delay` of the session timeout or more outlasts the session, so the request is lost, unless another keeps it open.
- At most 256 wait at once. One more is dropped, with no row in `ipmi-requests`, and the fault keeps its count.
- It is dropped as the service that holds it ends: as the surface crashes or restarts, cleanly or not, or the controller
  resets. Where IPMI over LAN is turned off it goes with the next datagram that comes, or at the end of its wait. The
  count stays used, and it has a row without a code.
- One that waits as the node moves to another level, or restarts after a panic, has no row.

### Pins

A pin is of Redfish alone. No IPMI command shows one, and a Set stores none of it. To put a value in front of both
surfaces, change the machine: hold a signal, replace a part, remove one.

### A command that says done and does nothing

A controller whose set has [`desync`][roost: capabilities.md#desync] may lose or put off what it answered as done,
over IPMI as over Redfish. The `desync` platform may lose a power-on. With the host off, arm that:

```
curl -s -H "$AUTH" -d '{"controller": "bmc", "effect": "power-on"}' $O/desync/arm
ipmitool -I lanplus -C 17 -H 127.0.0.1 -p 8623 -U admin -P example-password-1 chassis power on
```

The control is answered with 00h and the host stays off, on both surfaces. The next one works.

### A service that hangs, crashes or goes stale

Where the set's `surface-life` names `ipmi`, the IPMI service has a life of its own, apart from that of Redfish. No
platform of the test roost states it. To try it, copy the roost and add a line to the `surface-life` in
`platforms/surface/controllers/bmc/L1.yaml`:

```yaml
  surface-life:
    redfish:
      # as it is
    ipmi: {restart: 30s}
```

Then set its state by [`surface-set`](operator.md#surface-life). Without that line the call is a 409.

```
curl -s -H "$AUTH" -d '{"controller": "bmc", "surface": "ipmi", "state": "stale"}' $O/surface/set
```

| State | A client sees |
|---|---|
| `stuck` | no answer: each datagram is read and dropped |
| `crashed`, `restarting` | on Linux, where the kernel lets it, a closed port (ICMP port unreachable); elsewhere, no answer. On kernels before about 5.10, refusing needs a privilege. Every IPMI session has ended, and no Redfish one |
| `stale` | answers from a copy of what it showed as it went stale |

It shares its controller's fate: it answers nothing while the controller is down, or while a load has left all of the
controller stuck.

Its `triggers` count requests, or the sessions open at once. A request is what `ipmi-requests` lists, so a login, a ping
and a datagram that is dropped count for nothing. The request or the login that takes the load over its count meets the
new state: where that answers nothing, it has no answer, no row and no fault.

On a **stale** surface:

- What it tells of the machine and the controller is from the copy: users, channel, device, chassis, boot options, LAN
  configuration, sensors, FRU devices, the event log and its clock, the settings of serial over LAN and the vendor's
  commands.
- A write or a control reaches the controller as from a live one. Redfish shows it at once, and IPMI once the state
  ends.
- Logins, passwords, Test Password and whether a session still stands are judged by the accounts as they are. But the
  channel, its limit and the levels of the cipher suites are as the copy has them: a limit that is lowered meanwhile
  holds no login and no session until the state ends, and then all of them.
- Sessions stay open as the surface goes stale and as it catches up.
- Serial over LAN shows the output that the host had written by then, and the rest once the state ends. A console
  activated meanwhile shows nothing until then, and then all that the host wrote since the surface went stale. What is
  typed reaches the host at once. With `solNotices` the console is told of the host's power as it was.
- The status lists no `desync` row for it.

### A Redfish service that hangs

A tool can recover a stuck Redfish service by a Cold Reset over IPMI, unless a load of the controller left both stuck.

### Read what was asked

`ipmi-requests` lists the requests that came over IPMI, and `requests` those of both surfaces in the order they came:

```
curl -s -H "$AUTH" $O/ipmi-requests
```

A row has the times, the channel, the session, its level, the network function, the command, the completion code, the
length of the data and any fault, but never the data. A request that a fault left neither carried out nor answered has
no code. A login, a ping and a packet of serial over LAN are no requests. [operator.md](operator.md#the-calls) has the
rest.

### Repeat it as a scenario

A [scenario](scenarios.md) has an `ipmi` step, which sends one command and judges its completion code and bytes, or
holds a login to be refused. Such a scenario has `ipmi` in its `needs`. The test roost's `ipmi-account`, `ipmi-boot`,
`ipmi-event-log`, `ipmi-power` and `ipmi-sensor` hold the two surfaces to each other. [scenarios.md](scenarios.md#steps)
says how to write one, and [roost.md][roost: roost.md#scenarios-scenariosyaml] has the keys.

## State it for a platform

The least is one line in the controller set of the BMC, at each level that serves IPMI:

```yaml
# platforms/<platform>/controllers/bmc/<level>.yaml
ipmi: {}
```

The node then does all that the [middle column](#what-it-does-by-default) says. `tyto roost scaffold` writes no `ipmi`,
as a capture of Redfish does not show it, so you add it by hand. In what order to state more:

1. **Who may log in, and how**: the family's `cipherSuites`, `roles`, `sessions` and `lockout`, and the set's `channel`.
   A tool fails on these first.
2. **What the machine has**: the set's `sdr`, `fru`, `sel` and `sol`, and the family's `device`. Without them a tool
   finds no sensors, no FRU devices, no log and no console.
3. **What the LAN commands may set**: `lan`. Each parameter is a place in the Redfish tree or a constant, and none can
   be set until you say so.
4. **How it differs from the default**: `bootFlagsExpire`, `users`, `codes` and the rest, where you know that yours
   does.
5. **The vendor's commands** that your tool sends, as `oem`.

The family's keys say where a value is from, and the set's do not:

```yaml
# families/<family>.yaml
defaults:
  ipmi:
    lockout: {value: true, from: manual}
```

`tyto roost check` refuses what cannot be: a place that the capture has no value at, a reading that the hardware never
has, a record that breaks its own format, an event log that the set does not model. It tells of a family that limits a
cipher suite and leaves out `suiteLimits`, as no login is held to that limit then, and of what a family states and [no node
does](#what-a-node-does-without). What you leave out it does not tell: start a node and read its
[status](serve.md#read-the-runs-validity), where each default is a `provisional` row. The `counted` platform and family of
the test roost are an example of nearly every key.

## How each part behaves

### Accounts

IPMI and Redfish have one set of accounts, unless the family gives IPMI [users of its
own](#where-ipmi-has-users-of-its-own). A change over one surface holds on the other at once. User 1 is the null user,
which is disabled and stays so; 2 to 17 are the accounts.

| Command | What it does |
|---|---|
| Get User Access | a user's access, and the counts of users |
| Get User Name | the first 16 bytes of the account's name, or zeros for an id without a user |
| Set User Name | renames an account that a client made, and ends its sessions; no name deletes it. The name that Get User Name gives changes nothing when written back, cut or not. On an id without a user it makes an account, as below |
| Set User Password | sets a password of 16 or 20 bytes, under the account policy, and ends the account's sessions as a Redfish write does; tests one; enables or disables the account, which Redfish shows as `Enabled` |
| Set User Access | gives the account the role that the family maps to the level. Where no role has the level, or several do, it is refused. The account's Redfish sessions stay open and have the new role from their next request; its IPMI sessions are lowered where the new level is lower, and never raised. With messaging off the account has no login over IPMI, and Redfish is unchanged |

An account made by Set User Name has the role at the lowest level. It is disabled, has no password, and has messaging
off, so give it a password, enable it, and turn messaging on by Set User Access before it logs in over IPMI. One made
over Redfish has messaging on.

An account that the node was started with keeps its name and its role, and no client deletes it, over either surface: a
Set User Access that would give it another role changes nothing. It can be disabled, the last administrator too; a
factory default brings it back. Over Redfish no request deletes the account whose token or password it carries either:
it is answered as one that the role does not allow.

In Redfish an account's `AccountTypes` is `Redfish` and `IPMI` where it may use both: its role has a level, messaging is on, and
its name and password are [ones that IPMI takes](#who-cannot-log-in). It is `Redfish` alone otherwise, at a bundle that serves no
IPMI, and where IPMI has [users of its own](#where-ipmi-has-users-of-its-own). Whether the account is enabled or locked is
not told by it. A list that the capture holds of the account at that path stands instead, whatever the account may use.

What a command here changes of what an account reads as over Redfish changes the account's `ETag` too. A password shows in no
read, so a new one changes the tag only where `AccountTypes` changes with it.

A lockdown refuses every write of these. A write that waits behind others is judged again as its turn comes. Where its
session has ended by then, as its account was deleted, disabled or given another password, or the controller restarted,
it changes nothing and has no answer. Where the session was lowered below the command's level it is refused for that.
Setting the password that an account has succeeds and ends nothing, unless the family says otherwise. A test of a
password is no login, and does not count towards the lockout.

#### Who cannot log in

IPMI takes a user name of at most 16 bytes and a password of at most 20. An account over either is accepted, the
accounts file's too, and logs in over Redfish alone.

Nor can one whose password a [restore](operator.md#take-a-snapshot-and-restore-it) did not bring back. IPMI needs the
password itself, and a snapshot holds only its digest, beside the user id, what IPMI set of the account's access, and
that there was a password. So after a restore an account that was created, or whose password was changed, while the node
ran logs in over Redfish alone until its password is set again. An account with its password of the accounts file is not
affected. A restart of the controllers, and a move between bundles, by way of one that serves no IPMI too, keep every id
and password.

At a bundle that serves IPMI, the status lists each such account as a `no-ipmi-login` divergence with the reason.

#### What ends the sessions

Every IPMI session ends at a restore, a restart of the controller, a
[`machine-replace`, `machine-remove` or `machine-reseat`](operator.md#replace-the-bmc) of the BMC, a move between bundles, a crash or a restart of the IPMI service, and as IPMI over LAN is turned off.

#### Where IPMI has users of its own

With the family's `users` as `split`, which the `IPMI users` row of the status shows, IPMI has a table of its own. It
starts with the accounts that the node was started with, so each of them logs in over both surfaces. From then on no
command here changes a Redfish account or ends a session of one, and no Redfish request changes a user. The commands
work as above, but for these:

- Set User Name makes a user without access, disabled and with messaging off: give it a level with Set User Access. Its
  name may be one that a Redfish account has.
- Set User Access gives a user any level, whatever the family's roles have.
- Failed logins count and lock on the surface that they came over, those over IPMI only where the family's `lockout`
  says so. The account policy that Redfish shows holds for both.

A user that the node was started with keeps its name and its level here too, and a factory default puts both tables
back. What is said above of a restore is then of these users: a snapshot holds them beside the accounts, at a bundle
that serves no IPMI too, and the status lists one as `IPMI user <id>`. Of a password set over Redfish the node holds the
digest alone.

### The channel

Set Channel Access sets whether the channel takes messages, and its highest level. There are two settings:

- The one **in force** is put back to the one that is kept by every reset of the host, one that its OS carries out
  included, or its power going off, and by a restart of the controller, a move between bundles, a crash or a restore.
- The one that is **kept** outlasts all of these, and a snapshot holds it once a client has set it.

A factory default puts both back to what the platform states.

A channel with messaging disabled answers a ping and nothing else outside a session: no login is taken. Sessions already
open go on, and an administrator's can enable it again. With none open, where only the setting in force was disabled,
restart the host over Redfish, or restart the controller:

```
curl -s -H "$AUTH" -d '{"controller": "bmc"}' $O/controller/reset
```

Where the kept setting was disabled too, only a factory default or a restore of a snapshot from before brings it back.

### Power, resets and the identify light

| Command | What it does |
|---|---|
| Get Device ID | gives the numbers that the family states, or zeros, and the version of the controller's firmware, that of the one the set names where it has several |
| Cold Reset | restarts the controller, as below |
| Warm Reset | the same, where the family states `warmReset` |
| Get Chassis Status | the power as the controller has it, which is what Redfish's `PowerState` says at that instant; the restore policy; whether the AC failed, or the system was put on over IPMI; and the identify state |
| Chassis Control | power down, power up, power cycle, hard reset, diagnostic interrupt and soft shutdown |
| Chassis Identify | has the chassis show itself for a number of seconds, 15 where none is given, or until it is told otherwise |

**Chassis Control** does to the machine what a Redfish reset of the same act does, in the same time. The set says which
act each control is, and the status lists them. The code 00h means that the machine took it, not that it is done. A
control with nothing to do changes nothing and answers 00h: power up when it is on, and power down, a hard reset, a
diagnostic interrupt or a soft shutdown when it is off, and one that asks for what is under way already, as a second power
down within the time of the first. A power down also ends a start or a reset that is under way, and the machine stays off.
These are refused:

- a power cycle when it is off, whatever act the set has it do, with the code for `state`; a cycle that is under way has it
  off for its time too;
- a control that a power constraint or another transition under way does not let, with the code for `state`;
- a power cycle that a guard of the hardware does not let, with the code for `state`. Where the set has the control do
  [`dc-cycle-or-skip`][roost: capabilities.md#reset] it answers 00h and [skips the cycle](operator.md#resets-that-a-guard-keeps);
- one under an update that locks the controller's writes, with the code for `busy`.

Lockdown leaves every control open, as it does a Redfish reset of the system.

**Cold Reset** is answered first. The controller then restarts, as for the `GracefulRestart` of its Redfish manager. The
host's power and its signals go on. Every IPMI session ends, and every Redfish session too but on a set with
[`reset-keeps-sessions`][roost: capabilities.md#reset-keeps-sessions]. It brings back a Redfish service that is
stuck, by an act or by a load scoped to the surface. Where a load has left all of the controller stuck it has no answer,
like any other reset that a client can ask for. Lockdown refuses it, as it refuses the Redfish reset of the manager, and
so does an update that locks the manager's reset.

**Get Chassis Status** reports no fault, no intrusion and no disabled button, whatever faults stand on the machine. The
last power event is unknown, and its bits clear, after a restart of the node's controller by a crash, a move between
bundles or a restore.

**Identify.** Where the set's `identify` names a place, Redfish shows the state there, and Get Chassis Status has it lit
only while the place holds the value for that. A lockdown leaves Chassis Identify open, and a PATCH of that place alone.
What becomes of it:

| | An identify for a time | One without an end |
|---|---|---|
| A write of the place over Redfish | ended | takes the value written |
| A restart or a crash of the controller, a move between bundles | ended | stays where Redfish can write the place, as that write would; ended elsewhere |
| A snapshot and its restore | never in a snapshot, ended by a restore | as the snapshot has the place; ended where Redfish cannot write it |

Where the set names no place, Get Chassis Status alone shows it, and the status lists an `ipmi-only` divergence.

### The boot flags

The boot flags, parameter 5 of the boot options, are the controller's boot override, the one that Redfish shows under
`Boot`. A write over either surface shows on both, unless the set [splits the
stores](#where-ipmi-has-a-boot-store-of-its-own). A Set passes what a PATCH of the override does. Lockdown refuses it,
an update that locks the controller's writes does, and what the set or the capture does not take has the code for
`field`, CCh by default. The flags are the system's override also where a settings resource takes it, beside the system or
alone.

| Boot flags | The override |
|---|---|
| not valid | `BootSourceOverrideEnabled` is `Disabled`, and no boot takes them. They read back as for the next boot alone, persistent or not, as `Disabled` has no word for that. A Set of these writes the target and the mode too; where the override does not take them, it disables the override and leaves them as they were |
| valid, for the next boot alone | `Once` |
| valid, persistent | `Continuous` |
| legacy, EFI | `BootSourceOverrideMode` is `Legacy`, `UEFI`. Where the override takes one mode alone, the bit says nothing: that mode is set, and reads back |
| device 0, 1, 2, 4, 5, 6 | `BootSourceOverrideTarget` is `None`, `Pxe`, `Hdd`, `Diags`, `Cd`, `BiosSetup` |
| device 15 | `Usb`, or `Floppy` where that alone is taken; both read as 15 |

**Devices without a word.** The override has none for the disk in safe mode (3) and the media that the controller
redirects (7, 8, 9 and 11), among others. A Set of one is answered with 00h and writes the rest of the flags, valid or
not, the EFI bit included, and the target stays as it was. That is a trap: a client that asks for a safe mode once arms
the device that stood before. By default that is none where a boot took the last flags; where the target is kept (below),
it is the device the boot took. A device that the override has a word for
and does not take is refused with the code for `field`. A target that has no device, such as `UefiTarget`, reads as
device 0, with the valid bit as the override has it.

**What a boot does with them.** The flags stay until a boot takes them or a client writes them, over a restart of the
controller, a loss of AC, a crash and a snapshot, as a setting of the controller does. A boot takes those for the next
boot alone, whichever surface set them: they are then no longer valid, the override is `Disabled`, and by default they are of
no device and its target is `None`. The mode stays.

A set that gives its boot override `targetAfterOnce: keep` has the target stay as the boot took it. So does a capture
whose allowable targets list no `None`, whatever the set states, as a write of `None` would fail there. The flags then
stay of the device the boot took, with the valid bit clear. That is the device the trap above arms: a Set of a safe mode
once, which is answered and not taken, arms that device again.

Any boot takes them, whoever asked for it, as the host's firmware would: a reset over Redfish and the power button do as
a Chassis Control does. The IPMI specification has it otherwise: the controller would clear the valid bit at a reset or
a power cycle that no Chassis Control asked for.

A factory default leaves an override that either surface set as a boot does, whether or not a boot ever took one: its target
is `None`, or stays where a boot leaves it. An override that nothing ever set stays as captured. Where the stores are split, a factory default empties the one that no
boot takes, its mode too, and it shows what was captured.

**What else the flags ask for.** Neither the controller nor the boot does anything with it:

- A CMOS clear and a verbosity read back as they were set, until the boot that takes the flags, their expiry, another
  Set or a PATCH of the override. The CMOS clear goes where the flags go, over a restart, a loss of AC, a crash, a move,
  and a snapshot and its restore; of these the verbosity outlasts the restore alone. Where a [desync
  rule][roost: capabilities.md#desync] loses a Set or puts it off, both stay those of the flags that stand, unless the
  rule reports what was asked; they come with a Set that lands late.
- These are taken and read as zero: a locked keyboard, reset, power or sleep button, a blank screen, console
  redirection, progress traps, a password bypass, the shared mode and the mux setting of the serial port, a device
  instance.
- A reserved bit, a reserved value and a mux setting that IPMI does not define are refused with the code for `field`.

**The other parameters** are what the controller alone holds, and Redfish shows none of them:

- 0, set in progress: 0 or 1. A Set of 1 where it is 1 has the code 81h. The commit, 2, has the code 81h always, and
  does nothing. A restart of the computer puts it at 0.
- 3, what keeps the flags valid. Its bits read back as they were set, and do nothing unless the flags
  [expire](#where-boot-flags-expire).
- 4, the boot info acknowledge: the bits that its mask names are set.

A Set without data marks a parameter as locked or invalid, or takes the mark off. Get shows the mark, and it does
nothing else. A restart, a crash and a move each put parameters 0, 3 and 4, and the marks, back to zero. A restore puts
them back as the snapshot has them, and to zero from a snapshot that says nothing of them.

Any other parameter has the code 80h. So has each of these where the family's `unservedBootOptions` lists it, and all of
them where the controller writes no boot override: the `IPMI boot store` row of the status says so.

#### Where boot flags expire

With `bootFlagsExpire: {value: true, from: manual}` in the family, the controller clears the valid bit where no boot
begins within 60 seconds of node time after a Set of valid flags, and Redfish shows `Disabled`. To see what a tool does
there that is late with its reset, set the flags, advance the clock by a minute, and have the tool reset the machine.

The expiry is no write of the override that a [desync rule][roost: capabilities.md#desync] counts or loses. Bit 3
of parameter 3 keeps the flags: while it is set no countdown clears them, and a Set without it begins the countdown of
flags that IPMI set. This becomes of the countdown and of those flags:

| | The countdown | The flags |
|---|---|---|
| A boot that begins, whichever surface asked for it | is over | stay for the boot, which takes them |
| A Chassis Control that the machine takes, where no boot begins | starts again, at 60 s, if it goes on | stay meanwhile |
| Another Set of valid flags | starts again | as set |
| A Set of parameter 3 with bit 3 | is over | stay |
| A Set of parameter 3 without bit 3 | starts, at 60 s, unless it goes on already | stay meanwhile |
| A PATCH of the override over Redfish, but where the stores are split | is over | as written, and without an end |
| A PATCH of `BootOrder` alone, a lockdown | goes on | as they were |
| A restart of the controller | is over | no longer valid, kept by parameter 3 or not, unless a boot has begun |
| A factory default | is over | taken away, whatever boot has begun |
| A loss of AC, an AC cycle included | is over | no longer valid, whatever boot has begun or follows |
| A loss of the controller's own image | is over as the controller boots again | stay until then |
| A crash of the controller, a move between bundles | goes on with what it had left | as they were; a bundle that serves no IPMI boot flags, or whose flags never expire, drops the countdown and keeps the flags; one that drops IPMI's boot store, or gives it one of its own, drops the countdown with them |
| A snapshot and its restore | goes on from what it had left when the snapshot was taken | as the snapshot has them |

Flags set at a level whose family never expires them have no countdown after a move to one whose family does, until a
Set of the flags there begins one, and a restart and a loss of AC there leave them.

Flags that parameter 3 kept over a crash, a move or a restore still have no countdown, until a Set of parameter 3
without bit 3 begins one.

#### Where IPMI has a boot store of its own

The `IPMI boot store` row of the status says whether the set splits the stores, and which one a boot takes, as in
`split, a boot takes IPMI's`. Then each surface shows and writes its own, and a boot leaves the other as it was.

The one that no boot takes starts empty, as `Disabled`, and only the controller holds it. It goes on over a restart, a
crash and a snapshot. A factory default empties it, and so does a move to a bundle whose set does not split the stores
alike. A write of it never reaches the machine, so an armed `boot-override` of a desync neither loses it nor is used up
by it. `BootOrder` stays one for both. A countdown is of the flags that IPMI has.

### The LAN configuration

The address, the mask, the gateway, the MAC, the VLAN and the source of the address are by default what Redfish shows of
the first address of the manager's first `EthernetInterface`, and none is settable. The set may have another place or a
constant for each parameter that it has a [key][roost: roost.md#ipmi-1] for, and the status lists the place of
each that has one, and names those that are constant. A MAC address that a row of the platform gives to a part is that of the
new part after a `machine-replace`. Only what Redfish shows changes: the node still listens where it
did, and its sessions go on.

| Parameter | What it is |
|---|---|
| 0, set in progress | what the controller alone holds, 0 or 1 |
| 1 and 2, the authentication types | those of IPMI 1.5 that the family says it offers, alike for each level |
| 3, 4, 5, 6, 12, 20 | the address, its source, the MAC, the mask, the gateway, the VLAN |
| 7, 10, 11, 13, 14, 15, 16, 21 | the header, ARP control, the ARP interval, the gateway's MAC, the backup gateway and its MAC, the community string, the VLAN's priority |
| 22, 23, 24, the cipher suites | how many the family offers, their ids, and the highest level of each in that order, [which a client can set](#the-levels-of-the-cipher-suites) |
| 26, the threshold of bad passwords | none, the code 80h, but where the family's `badPasswords` has it: the account service's lockout, its times rounded up to tens of seconds; zeros where it locks nothing, or where the family does not count IPMI's failures |

A Get may ask for the revision of the parameters alone.

Any other parameter has the code 80h, and a Set of one that is not settable has 82h, in lockdown too. A place that shows
a null, or a value that the parameter has no data for, reads as zeros. Where there is no address either, the mask reads
as 255.255.255.255 instead, unless the set states it as a constant.

`ipmitool lan print` of version 1.8.19 exits 1 where the threshold of bad passwords, parameter 26, is not served, as by
default. It has printed all the rest by then.

A Set is the PATCH that says the same, and is refused as that is: with the code for `state` in lockdown, the one for
`busy` under an update that locks the controller's writes, and the one for `field` where the parameter or the PATCH does
not take the value. More of a Set:

- It is in force at once, so a client that sets the address, the mask and the gateway one after another shows each step
  on both surfaces.
- A place in an array, as the first of `IPv4Addresses`, is written by a PATCH of the whole array with the rest of it as
  it is, so a member that a client's PATCH left out of its object is put in. Where a client has taken the object itself
  away over Redfish, as by a PATCH of an empty array, or the family shows no such resource for now, the Set has the code
  FFh.
- The source may be set to 1, `Static`, to 0, which is `Static` too and reads as 1, or to 2, `DHCP`. While it reads as
  2, a Set of the address, the mask or the gateway has the code for `state`, whatever it gives and however long that is;
  a PATCH still changes them.
- It takes no mask with a gap in it, nor 0.0.0.0, with the code for `field`; a PATCH does.
- A VLAN that is turned off keeps its id.

A Set of 1 to set in progress where it is 1 has the code 81h, and refuses no other Set. The commit, 2, is taken where it
is 1, and does nothing, as each Set is in force already; elsewhere it is refused with the code for `field`. A restart of
the computer or of the controller, a crash, a move between bundles and a restore put it at 0.

#### The levels of the cipher suites

Parameter 24 tells the highest level of each suite, an administrator's for one that the family gives no limit. It is
settable whatever the set says, as `ipmitool lan set 1 cipher_privs` does. A Set gives a level to each of 16 places, in
the order in which parameter 23 lists the suites; that of a place without a suite is kept, and says nothing. A level
above 5 and a reserved byte that is not zero are refused with the code for `field`.

The levels are a setting of the controller, which Redfish does not show. They outlast a restart, a loss of AC, a crash,
and a snapshot and its restore. A factory default puts back those of the family, and so does a move to a bundle whose
family offers other suites, or the same in another order.

A login is held to its level only where the family's `suiteLimits` is true. There a suite without a limit holds none
until a client sets the levels. From then on each login is held to what was set, in place of the family's limits: a
suite at level 0 has no login, and one whose family gives it no limit is held too. No open session changes.

### Sensors

| Command | What it does |
|---|---|
| Get SDR Repository Info | the number of the records. Nothing can add to them, so there is no free space, and no time of a change is told |
| Reserve SDR Repository | a reservation, which ends the one before it, whoever has that |
| Get SDR | a record or a part of it, and the id of the next. A part that does not start at the first byte needs the reservation that holds, C5h else; more than a message has room for is refused with CAh |
| Get Sensor Reading | the raw value, and the thresholds it is past or the states asserted |
| Get Sensor Thresholds, Get Sensor Hysteresis | what the sensor's record says of them, until one is changed: then the byte that is nearest to each number of the machine |
| Set Sensor Thresholds, Set Sensor Hysteresis | changes those of a sensor of a signal, where the record's `thresholdAccess` or `hysteresisSupport` is 2. The upper byte of its `readingMask` says which thresholds, and CCh refuses the others, those that would be out of order, and a hysteresis so wide that no reading would be back. Needs the operator level |
| Get Sensor Reading Factors | what the sensor's record says of them |

The records are those of the set's [`sdr`][roost: roost.md#sensor-data-records]. Nothing over IPMI changes a
record: it goes on holding the first thresholds. What a client sets shows on every surface, as the number that the byte stands for.
None of it trips the throttle or the protection of the hardware, or keeps one from its work: those go by the metal's numbers.

A sensor reads what a Redfish sensor of the same source reads at that instant, so every act on the machine shows in
both. On the `counted` platform, put one past a threshold with `machine-hold`:

```
curl -s -H "$AUTH" -d '{"signal": "card1.temp0", "value": "45"}' $O/machine/hold
```

and end that with `machine-release`:

```
curl -s -H "$AUTH" -d '{"signal": "card1.temp0"}' $O/machine/release
```

The controller judges the thresholds at each second of the node's clock, and at each act, whether or not a client asks.
A threshold that was reached stays so until the reading is back past it by more than its hysteresis. What crossed a
threshold between two of these and came back is not seen, as it is in no Redfish reading either. A sensor of a part that
is absent or has no power has no valid reading, and answers in the family's form.

The thresholds and the hysteresis of a sensor of a signal are those of the signal's [limits](operator.md#change-a-limit), and
its status tells which of them the machine is past. Those are the [limits][roost: roost.md#limits] of the hardware file,
and for a signal that has none there, the thresholds that its record compares the reading with, by its `assertionMask` and
`deassertionMask`, at the controller's level:

- **Hardware limits** are judged by their numbers. Between two raw values the two can seem to differ: a reading just below a
  limit may round to the raw value of the threshold, and is not past it.
- **A record's limits** are judged by its raw values: a reading that rounds to the raw value of a threshold has reached it, the
  upper thresholds go by the positive hysteresis and the lower ones by the negative one, and where the raw values fall as the
  reading rises, an upper threshold is passed by a falling reading. The first such record of a signal, in the order of the
  records, gives the limits. Another that compares the signal alike has them too.

Every other sensor with thresholds compares them itself, by its record alone, and nothing sets them: CCh refuses, and no
limit of the list is theirs. These are a sensor of a constant value, one of a signal that another record compares
otherwise, and one whose record can give no limits: a threshold of it is no number of up to 9 digits, or a signal of the
hardware file has the name that a limit or hysteresis of its source would have. What such a sensor was past, which its
hysteresis goes by, is forgotten at a restart of the controller, a crash, a restore and a move to another level.

A restart of the controller, a crash and a restore end every reservation. What is past a limit is the machine's: it holds
over the first two, and a snapshot and its restore keep it.

### FRU devices

| Command | What it does |
|---|---|
| Get FRU Inventory Area Info | the size of a device, which is read by bytes |
| Read FRU Data | a part of a device, after the number of its bytes. A read that asks for more than the family gives at once, or than is left, is cut to that; one that starts at the end or past it is refused with C9h |

The devices are those of the set's [`fru`][roost: roost.md#fru-inventory-devices]. One that there is not, and one
whose part is absent, answer with the family's code for `noDevice`, CBh by default. Nothing is written to them over
IPMI: what a device tells changes as the machine does.

A device tells of a part what the controller has of it at that instant, as Redfish does, so a replaced part changes both
at once. On `counted`:

```
curl -s -H "$AUTH" -d '{"component": "card1", "serial": "SYN-CRD-0002"}' $O/machine/replace
```

Each read is of the device as it is then, as of a controller that reads the part's memory at every request. Parts read
before and after a replacement do not join to one device: they mix the old text and the new, and an area's checksum
fails, so read the device again. A controller that keeps a copy until it looks for its parts again would show the old
part meanwhile; a `stale` surface does that.

### The event log

The log is the one that Redfish shows. A record that IPMI adds is in both, and so is an entry that a machine event or an
act appends where its model states an `event`; one without is in Redfish alone. A clear over either empties both.

| Command | What it does |
|---|---|
| Get SEL Info | the number of records, a free space of `FFFFh`, which is that much or more however full the log is, when a record was last added and the log last cleared, and whether it has dropped an event since, as it was full and stops |
| Reserve SEL | a reservation, which ends the one before it |
| Get SEL Entry | a record or a part of it, and the id of the next. A count of FFh gives the whole record, whatever the offset; with any other an offset of 16 or more, or a count over 16, has the code for `field`. No part needs a reservation, and one that is given must hold; C5h else. An empty log and an id that there is not have CBh |
| Add SEL Entry | appends a record of type 02h under an id and a time of the log's own, not those of the request. One of any other type is dropped, and answered as if it were stored, with the id that it came with. A log that is full and stops has the family's code for `full` |
| Clear SEL | clears the log at once, of all that is in it by then, with the reservation that holds. Its status, which needs that too, is always that of a clear that is done |
| Get SEL Time | the controller's clock, in seconds of UTC |
| Set SEL Time | sets [that clock](#the-clock-and-ntp) |

Get SEL Allocation Info, Partial Add SEL Entry, Delete SEL Entry and the two commands of the UTC offset are not served.

A family may have an add that stores nothing and reads of whole records alone, by `selAddsDropped` and `selReadsWhole`.

**Reservations.** One holds at a time, whichever session has it. It ends in two ways:

- by a command of IPMI: an Add SEL Entry of a whole record, also one that is dropped or refused, a Clear SEL that
  clears, and the next Reserve SEL;
- with the IPMI sessions as they all end: at a reset or a crash of the controller, a loss of AC, a factory default, a
  restore, a move to another level, a restart or a crash of the IPMI service, and as IPMI over LAN is turned off.

What a machine event, an act or a ClearLog over Redfish does to the log leaves it, so a clear takes entries that came
after the reservation too. A reservation holds no record in the log: the parts of one read under it are of one record
for as long as the log has that, and CBh says that it is gone. Read them by the record's own id, as 0000h and FFFFh name
whichever is the first and the last by then.

**What refuses a write.** A clear passes what a ClearLog over Redfish does. Lockdown refuses it, an add and a set of the
clock, and so does an update that locks the controller's writes. An add that stores nothing is refused alike, but needs
no room in the log. What the log's model states for `log-cleared` it appends after a clear over either surface.

**Records and entries.** A record's id is that of its entry in Redfish, up to FFFEh; the entry after that has 1 again.
An entry whose model has `fromSensor` has the record of an event of the sensor that reads the signal: its owner, number and type,
and which limit was passed at which reading, both as the sensor counts them. A crossing back is the same with the direction bit.
An entry that no record could hold takes room in the log, and IPMI passes over it, also in the time that a record was
last added. IPMI gives the records in the order of their ids, also where the capture lists the newest first; Redfish
lists the entries so once the log has changed. A record that a client added shows in Redfish as a `SEL` entry of the
severity `OK`, by its sensor and event. The event sent to subscribers for it names the message
`ResourceEvent.1.0.ResourceCreated`.

### The clock and NTP

A controller has [a clock](operator.md#the-controllers-clock), which is the node's plus an offset of its own. The offset
is zero until a client sets the clock, which takes an event log that IPMI serves. There are two ways:

- **Set SEL Time.** FFFFFFFFh, which says no time, has the code for `field`. ipmitool reads the time in the form of its
  locale: `LC_ALL=C TZ=UTC ipmitool ... sel time set "01/02/30 03:04:05"` is the second of January 2030, in UTC.
- **A PATCH of the place that the set's `clockAt` names**, where the set keeps it by `stored-settings`. Redfish shows
  the clock there, in the captured time zone or a `DateTimeLocalOffset` stored beside it. A value that is
  no date and time from 1970 to 2106 is refused as one of the wrong form.

The resource's `ETag` leaves the clock out: it holds as time goes by and when the clock is set, over either surface, and
any other change moves it. The offset is kept over a restart, a factory default, a loss of AC, a crash, a snapshot and a
move to a level that serves the log, but where NTP is then on. A `DateTime` that a client had stored at a level where
a PATCH of it does not set the clock is dropped by a move to one where it does, and by a restore there.

**While NTP is on**, the clock is the node's, as a synchronised one shows the true time, and no client sets it. Set SEL
Time has the code for `state`, whatever the time, and a PATCH at `clockAt` is refused whole with status 400 and the
message `PropertyValueConflict`, which names the clock and the NTP property. The set's `ntpAt` names the place that says
whether NTP is on, as `NTP/ProtocolEnabled` of the manager's `ManagerNetworkProtocol`; where the set names none, NTP is
off. So against a capture whose NTP is on, `ipmitool sel time set` fails until a client turns NTP off by a PATCH there,
as on `stored`:

```
curl -sk -u admin:example-password-1 -X PATCH -H 'Content-Type: application/json' \
  -d '{"NTP": {"ProtocolEnabled": false}}' $R/redfish/v1/Managers/1/NetworkProtocol
```

A PATCH of `{"NTP": {}}` [asks for nothing](operator.md#writes-of-objects-and-arrays), and NTP stays as it is. Where the
place is in an array and a PATCH of that array leaves the member out, NTP is on or off as the capture has it.

Wherever NTP comes to be on, the offset is gone: as a client turns it on, over a factory default or a restore that has
it on, and at a move to a level that does. What the logs have dated stays so, and later entries are dated by the node's
clock. Turning it off moves nothing: the clock goes on from there until a client sets it. NTP servers that do not answer
are not modelled. A pin of the place is of Redfish's view alone, and changes neither.

### Serial over LAN

A client reads and types at the serial console of the computer, as `ipmitool -I lanplus sol activate` does. The
activation names the port that the node is bound to, and ipmitool compares that with the one it dialled. You are the
host; for a host that runs in a virtual machine, the guest is the host, and
[which of its serial ports](serve.md#run-the-host-in-a-virtual-machine) is the console is the platform's to say. Write to the
console, and read what was typed there:

```
curl -s -H "$AUTH" -d '{"computer": "host", "text": "login: "}' $O/machine/console-write
curl -s -H "$AUTH" -d '{"computer": "host"}' $O/machine/console
```

The console is the computer's serial port, a stream and no state of the BMC, so serial over LAN reads it and types at it
directly.

| Command | What it does |
|---|---|
| Activate Payload | gives the session the console, at the port of IPMI over LAN. 80h while it is active, in the same session too; 81h where it, the user's access to it or the channel is disabled; 84h where the request does without the encryption that the session has |
| Deactivate Payload | ends it, with 80h where none is active. That of another session takes a login of the same user, or the level of an administrator |
| Get Payload Activation Status, Get Payload Instance Info | whether it is active, and in which session |
| Get Channel Payload Support, Get Channel Payload Version | what the channel carries |
| Get User Payload Access | whether a user may activate it, as each may by default |
| Set User Payload Access | sets that. It holds from the next activation on |
| Get SOL Configuration Parameters | the parameters 0 to 8, but for the bit rates where the set states none |
| Set SOL Configuration Parameters | sets the parameters 0 to 4. The intervals, the threshold and the retries hold for a console that is active too, the others from the next activation on |

**Output.** One session has the console at a time, and it starts with what the host writes from then on: what was
written before is not shown. Each packet goes again until the console acknowledges it or the retries are spent, when its
characters are lost and the stream goes on. A console that answers with a NACK holds the output up until it
acknowledges. Output that the 64 KiB bound took before it was sent is lost too, and the next packet has its overrun bit
set.

A retry interval of 0 has a packet's copies sent back to back, as IPMI says: with the 7 retries of the default, 8 copies
at once. The packet is lost where no acknowledgement comes within 10 ms of the last. A client far away needs an
interval.

**What was lost.** The status counts the characters lost in both ways as `solCharactersLost`. Characters that a console
took of a packet that was given up later are in it, since the packet goes and is lost as a whole. It leaves out what no
console was owed: what the host wrote while none was active, what a console flushed, and what was unsent or not
acknowledged as the console ended. Nor does it tell of what was typed. The answer does where the host did not take it,
but not where the host does not run: that is acknowledged, and lost without a word.

**Input.** A packet that is typed is taken whole, or not at all where the host has no room for all of it until it reads:
the answer is then a NACK of no characters, and the same packet may come again. What is typed while the host does not
run, as it is off or a reset holds it, is acknowledged whole and lost. A packet that was acknowledged and comes again is
answered as before, and is typed once; one that was refused is judged again, as the host may have room by then. A break,
and each other signal of the serial port, is acknowledged and does nothing: the host here has no port that would see
one.

| What happens | The console |
|---|---|
| the host stops running or runs again, at a power-off, a power-on or a reset that takes time | stays, is told nothing, and shows what the host writes next |
| another session deactivates it or closes its session | ends without a word |
| its own session does that | ends with the answer to the command |
| the channel takes no messages any more | stays, as its session does: the setting is for the logins and the activations after it |
| its session times out, its account goes, the controller resets or is restored, the IPMI service restarts or crashes, IPMI over LAN is turned off | ends without a word |
| the IPMI service is stuck | is sent nothing, and takes nothing typed |

**Notices.** A family with [`solNotices`][roost: roost.md#ipmi] tells the console more. A packet with the NACK and
the "character transfer unavailable" bits says that the host stopped running, and one with the NACK bit alone that it
runs again. What is typed between is refused with both bits. A command of another session's that ends it sends one with
the NACK and the "SOL deactivating" bits. Nothing is sent where its own command ends it, since a client may take the
first packet that comes for the answer.

**Its session.** What a client sends keeps its session open, an acknowledgement too. Output that nobody acknowledges
does not, so a client that vanished loses the session at its timeout.

**What is kept.** The settings and each user's access outlast a reset of the controller, and the snapshot holds them. A
factory default puts the set's back. The settings belong to a bundle whose set has `sol`: a move to one without it drops
what a client set, so that a move back finds the set's own, and a restore there of a snapshot that holds some is
refused. A user's access belongs to the account, and goes with it through both.

### A vendor's commands

tyto has no OEM or group-extension command of its own. A family states those of its controllers in its
[`oem`][roost: roost.md#oem-commands], and the status lists each in the row `IPMI OEM commands`: its function and
number, whose it is, the level it needs, and what it shows, sets or does, with `constant` for one that answers the same
always. An answer under function 2Ch or 2Eh begins with the group that the request names, also where a fault sets its
code, and a request too short to name one has the code for `length`, C7h by default.

Such a command shows what the controller has of the machine and of its own settings, as Redfish does, and does only what
Redfish could:

| A command that | Is |
|---|---|
| acts on the host | the reset that a chassis control would do. A lockdown lets it by. The family may have it refused while the host is on, or off, with a code of its own |
| sets something | the PATCH that says the same. It is refused with the code for `state` in lockdown, which lets by only the indicator that identifies the machine, or once the object that held the property is gone, and with the one for `field` where the value is none that the property may have |

Both are refused with the code for `busy` while an update locks such writes. A fault finds the command by `netFn` and
`command`, which are all that it and `ipmi-requests` know of it: commands of two groups with one number are one to a
fault.

## Where to go next

- [serve.md](serve.md) says how to start and stop a node and how to read its status.
- [operator.md](operator.md) has the acts on the machine, snapshots, and what else an operator does to a node.
- [test-a-tool.md](test-a-tool.md) puts them to use in a test.
- [roost.md][roost: roost.md#ipmi] has the keys of a family, [and those of a set][roost: roost.md#ipmi-1].

[roost: capabilities.md#boot-override]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md#boot-override
[roost: capabilities.md#desync]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md#desync
[roost: capabilities.md#reset-keeps-sessions]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md#reset-keeps-sessions
[roost: capabilities.md#surface-life]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md#surface-life
[roost: roost.md#a-user-table-of-its-own]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#a-user-table-of-its-own
[roost: roost.md#fru-inventory-devices]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#fru-inventory-devices
[roost: roost.md#ipmi]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#ipmi
[roost: roost.md#ipmi-1]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#ipmi-1
[roost: roost.md#limits]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#limits
[roost: roost.md#oem-commands]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#oem-commands
[roost: roost.md#scenarios-scenariosyaml]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#scenarios-scenariosyaml
[roost: roost.md#sensor-data-records]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#sensor-data-records
[roost: roost.md#serial-over-lan]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#serial-over-lan
[roost: capabilities.md#reset]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md#reset
[roost: roost.md#the-system-event-log]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#the-system-event-log
