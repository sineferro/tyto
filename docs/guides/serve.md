# Serve a node

`tyto serve` starts a simulated node: a Redfish endpoint over HTTPS for the tool under test, and an operator API on a
separate listener for you. This guide starts a node from a sanitized capture, then from a platform tree that models the
machine, shows how to read what the run tells you about itself, and stops it. To drive the node, read
[operator.md](operator.md), and to test a tool against it, [test-a-tool.md](test-a-tool.md). Every flag is in
[cli.md](../reference/cli.md) and [config.md](../reference/config.md).

Build tyto first, from the repository root, with `go build`. The commands below run `tyto` from your path.

## What a node needs

- **Accounts.** The file `--accounts` names holds one `user:password:role` line per account. Keep it at mode 0600. With
  no file, tyto generates one Administrator and writes its password only to the file `--inventory` names.
- **An operator token.** `TYTO_ADMIN_TOKEN` holds at least 16 bytes. It is read from the environment alone, never
  from a flag or a file. Without it `serve` exits 2.
- **Something to serve.** `--replay` names a sanitized capture directory, or `--platform` names a platform tree of the
  roost `--roost` names.

The examples use these, and the test roost, `testing/roost/`, which holds no capture of a real machine:

```
(umask 077; echo 'admin:example-password-1:Administrator' > accounts)
export TYTO_ADMIN_TOKEN=$(head -c 24 /dev/urandom | base64)
```

The token stays exported in that shell, and any other tyto command run there refuses it as a variable it does not
read: run the others from another shell, or `unset TYTO_ADMIN_TOKEN` first.

## Replay a sanitized capture

`--replay` serves a capture directory as it was taken: each part is answered by the controller that answered it, and a
write is refused as the family refuses it and changes nothing. A capture that still carries its `UNSANITIZED` marker is
refused with exit 4.

```
tyto serve --replay ~/roosts/lab/captures/sanitized/lab1-20261208T130052Z --roost ~/roosts/lab \
    --accounts accounts --addr 127.0.0.1:8443 --admin-addr 127.0.0.1:9443
```

`serve` prints the addresses it listens on, then runs until it is stopped:

```
redfish 127.0.0.1:8443
admin 127.0.0.1:9443
```

Where the platform serves IPMI over LAN, at any of its bundles, a third line names its UDP address. `--ipmi-addr` sets it,
`:8623` by default, every interface. With `--ipmi-addr 127.0.0.1:8623` the line is:

```
ipmi 127.0.0.1:8623
```

A client needs the port named, as its own default is 623. Behind a port mapping, publish it under the same number, which
[serial over LAN](operator.md#use-the-console-over-ipmi) tells its client:

```
ipmitool -I lanplus -C 17 -H 127.0.0.1 -p 8623 -U admin -P '<password>' session info active
```

On every interface, an answer leaves from the address its request was sent to on Linux. On macOS and the BSDs the route
chooses the address it leaves from, so a client that asks at a second address of the machine may get no answer: name that
address in `--ipmi-addr`.

Its users are the accounts of Redfish, and a client can change them there too:
[operator.md](operator.md#change-accounts-over-ipmi) tells what each command does to an account. A family may give IPMI
users of its own instead, which start as the accounts of the `--accounts` file, so that each logs in over both. The accounts
of the file keep their names and roles and are never deleted, but a client can disable each of them over IPMI, the last
administrator included: a factory default brings them back as the file has them.

It can control the machine too, and reset the controller:
[operator.md](operator.md#control-the-machine-over-ipmi) lists the commands.

The family of the node is the one the capture records. Name another with `--family`, which a capture that records none
needs. `--roost` lets the roost's own families load beside tyto's. A capture is made with [capture.md](capture.md);
it is safe to serve once `tyto capture verify` exits 0 on it.

A replay changes nothing a client writes. To let a client's `PATCH` of a captured resource stick, pass
`--replay-writes=pin`: the value is stored as an operator pin and reads back as written until you clear it. A pin is
a stand-in, and the run's status lists it.

Point the tool under test at the first address, with an account of the file:

```
curl -sk -u admin:example-password-1 https://127.0.0.1:8443/redfish/v1/Systems
```

The certificate is made for the run, so a client must be told to trust it or to skip the check, as `-k` does here.

## Model a machine from a roost

A replay answers as the capture did and never moves. A **platform tree** of a roost models the machine behind the
controller: its power, boot progress, firmware levels and controllers move as the real one would, and the operator can
press its buttons. Name the tree with `--platform`:

```
tyto serve --roost testing/roost --platform boot --accounts accounts
```

The tree's set names the capture it is served from, so `--platform` alone serves the tree's own capture. Add
`--replay DIR` to model another capture on the tree. The capture must fit the tree, and `serve` refuses one that does
not, with exit 4; [roost.md](../reference/roost.md) says what a tree requires of it.

A modelled node serves the same Redfish surface, with the machine's state bound into the answers. A client that powers
the system off sees it go off, after the delay the model gives. The operator API gains the machine's acts, the
controllers' resets and lockdown, and snapshot and restore. A model is not served with `--replay-writes=pin`.

What a client may change beyond the machine's power and boot is what the tree's sets switch on
([capabilities.md](../reference/capabilities.md)): firmware updates, staged BIOS settings, writes that do machine acts,
event subscriptions and the event stream, a replaced certificate and attested parts. A client may also write the account
policy and the session timeout ([operator.md](operator.md#accounts-and-sessions)).

## Serve a scenario's start

A scenario names where its machine starts. `--scenario` serves a node there, so a tool under test meets the level a
scenario would have begun on:

```
tyto serve --roost testing/roost --scenario relevel-fresh --machine levels --accounts accounts
```

The machine is the one the scenario applies to (its `needs` and `roles`); `--machine` names it, and may be left out
when the scenario applies to one machine only. Applying here is `needs` and `roles` alone: the scenario's `require` is
not judged, so a machine the harness would pass over for its `require` still counts. The bundle is the machine's own
entry in the scenario's `machines`, else
the scenario's `start`, else the tree's only bundle. The node serves that bundle's own capture of the machine, as
`--platform` and `--bundle` would. A scenario's steps are not run, but its `schedule` is: the node is loaded with it
before it is announced, so an
`after: 0s` entry has been made when a client first connects, and the others fall due on the node clock (wall time,
unless you advance or rescale it). Every node of `--count` has it. A node that refuses an entry ends the start with
exit 4. The flag excludes `--replay`, `--platform`, `--bundle`
and `--family`, and `--machine` needs `--scenario`. `serve` refuses, with exit 2, a scenario the roost lacks, a machine it
does not apply to, several machines and none named, and a tree of several bundles that the scenario gives no start; and,
with exit 4, a scenario that does not read and a start its tree lacks. The node takes the `level` act as a node served
with `--platform` does: it moves to the new bundle's own capture. A machine with no tree has no such act.

## Choose a machine or platform

List the roost's `platforms/` directory: each subdirectory is a tree you can serve. Each holds the `bundles/` that say
which firmware level every controller runs.

```
$ ls testing/roost/platforms
boot  counted  desync  enumerated  integrity  levels  media  pair  refuse  relay  riser  riser-default  stage  stepped
stored  surface  update  uplevels
```

- A tree with one bundle needs no more than `--platform`.
- A tree with several refuses, with exit 2, until you choose one with `--bundle`:

  ```
  $ tyto serve --roost testing/roost --platform levels --accounts accounts
  tyto serve: platforms/levels is refused: the tree has several bundles: name one
  $ tyto serve --roost testing/roost --platform levels --bundle b2 --accounts accounts
  ```

- A machine is a file in `machines/`. It is the data a fixture is built from, and a tree's set may name it as its
  capture. You choose a machine by choosing the tree that models it. [roost.md](../reference/roost.md) says how a tree
  names its capture, and [concepts.md](../concepts.md) says what a machine is.
- A name that is not in the roost is refused with exit 4, as `platforms/nope is refused: the platform tree does not
  load`. Naming neither `--replay` nor `--platform` is a usage error, exit 2.

To serve several nodes in one process, give `--count N`. Node `i` takes the ports `--addr`, `--admin-addr` and
`--ipmi-addr` name plus `i-1`, and serves its own identity, drawn from the capture's under `--deployment-id` and its number. `--inventory` writes
a JSON record for each node, at mode 0600: its addresses, first Administrator and password, and the serials, UUIDs and
MACs it serves.

`--test-ca` has a node whose tree attests parts re-sign them under a test certificate authority, whose root is drawn
from `--deployment-id`, so that every node of a deployment shares it. A client that trusts the root, which the operator
API gives at `attestation/root`, can verify each part's chain and signed measurements
([operator.md](operator.md#attestation)). Anyone who knows the deployment's id can draw its keys: trust the root only in
a test.

## Read the run's validity

A simulator that silently invents answers misleads the tool under test, so every node says what it invented. Read it from
the operator API, which answers plain HTTP:

```
curl -s -H "Authorization: Bearer $TYTO_ADMIN_TOKEN" http://127.0.0.1:9443/admin/v1/status
```

The answer is one object, `runValidity`. Its members:

| Member | Holds |
|---|---|
| `mode.run` | `R-replay` for a replay, `L0` for a node modelled on a platform tree |
| `unvalidated` | each controller running on no profile of its own: its key, and why |
| `source` | each value in use that no capture supplied: its controller, name, value (text, or a list) and `from` |
| `pins` | the operator pins in force |
| `warnings` | what the import noted, in fixed words, such as `importer: the bodies give no platform key` |
| `unknown` | answers no fingerprint of the family names, served as the BMC's |
| `exposure` | true when the operator listener is on an address the tool under test could reach |
| `uncalibrated` | the capacity values (session cap, connection cap, socket guard) no capture calibrated |
| `fixtures` | the capture each controller's set came from: its level, when it was taken and its age on the node clock |
| `unmodelledWrite` | a modelled node's writes no model stands behind, which it refused, each counted |
| `dark` | the controllers a bundle the node was at served and its bundle now does not, their state held aside |
| `divergences` | ways the run answers otherwise than the platform would |
| `failures` | a panic recovered at a node's boundary, which restarts its controllers as their reset does (each keeps its store, lockdown, accounts and metric report entries, unless the crash left them unreadable, when it starts as composed and that panic is listed under its id, and loses its sessions; unlike a reset, their request logs start empty, the old entries counted as dropped; a replay restarts as after an AC restore), or a Redfish or IPMI port that could not be listened on again, with its marker; absent until one occurs |
| `requestsDropped` | how many entries the log of the requests over Redfish gave way to newer ones |
| `ipmiRequestsDropped` | how many the log of those over IPMI did |
| `solCharactersLost` | how many characters a host wrote for an active console of serial over LAN that were dropped before they were sent or given up after their retries. What a console flushed, and what was under way as it ended, [is not counted](operator.md#use-the-console-over-ipmi) |
| `scheduleFailed` | how many scheduled acts failed, the [schedule](operator.md#schedule-an-act) never trying one again |

The members after `exposure` are listed only when they hold something. The full shape is in
[operator-api.json](../reference/operator-api.json).

### Where a value came from

The `source` list holds only values no capture supplied, so a value the capture holds is not in it. Each row says, in
`from`, where its value came from:

- `roost` or `embedded`: the family the node is served on, and whether the roost or tyto defines it.
- `manual` or `emulated`: the family's author wrote it in, and chose the label. `manual` is the usual one, from a manual
  or from watching a BMC; tyto gives `emulated` no behaviour of its own.
- `provisional`: nothing the roost holds says what this machine does, so tyto chose a default. It may differ from the
  real machine.
- `client`: a client set it while the node ran, as the IPMI channel's limit or a setting of serial over LAN.

A `provisional` row is the one to read. The `boot` platform of the test roost lists, for the BMC, a controller boot of
`30s` and a host power delay of `2s`, both `provisional`: a test that depends on how long a real controller takes to
boot has learned nothing from this run. Give the family the real value, from a capture or by hand, and the row stops
being `provisional`.

A result from a run with rows in `unvalidated`, or with `provisional` rows that bear on what you tested, means less than
it appears to. Check the status before you trust a result, and again after the run: `unmodelledWrite`, `divergences` and
`failures` fill as the node runs. `GET /admin/v1/requests` lists each request the node answered, with its status, and
marks one a pin or a fault changed.

## The operator listener and stopping

`--admin-addr` takes a `host:port`, `127.0.0.1:9443` by default, or `unix:<path>` for a socket:

```
tyto serve --roost testing/roost --platform boot --accounts accounts --admin-addr unix:/tmp/tyto-admin.sock
curl -s --unix-socket /tmp/tyto-admin.sock -H "Authorization: Bearer $TYTO_ADMIN_TOKEN" \
    http://localhost/admin/v1/status
```

The socket is made at mode 0600 and removed when the node stops. The operator API changes what the node answers, so keep it
off any network the tool under test can reach: the loopback default or a socket. `status` reports `exposure` when it is
anywhere else. It speaks plain HTTP, not TLS. On a replay the machine and controller routes, `snapshot` and `restore` answer
404; see [operator.md](operator.md). The Redfish address defaults to `:8443`, every interface; give `--addr 127.0.0.1:8443`
if the tool under test runs on the same host.

Stop the node with SIGINT (Ctrl-C) or SIGTERM. It exits 0. From a script, stop the process you started, by its PID:

```
tyto serve ... &
pid=$!
...
kill -INT "$pid"; wait "$pid"
```

Exit codes: 0 stopped by a signal, 2 a usage error (a bad flag or address, a missing token), 4 the input is refused, 5
internal. [exit-codes.md](../reference/exit-codes.md) lists them all.
