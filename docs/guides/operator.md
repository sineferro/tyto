# Drive a node with the operator API

The operator API is how a test or a person changes a served node while the tool under test talks to it: step its clock,
press a machine's power button, inject a fault, pin a value, save its state and put it back. This guide lists what you
can ask, shows three worked calls, and says how the API refuses. Start a node first, as [serve.md](serve.md) describes.

The complete description, with every body's members and every status, is the OpenAPI document
[operator-api.json](../reference/operator-api.json). A modelled node serves the same document at
`/admin/v1/openapi.json`, to a call that bears the token.

## The calls

The API lives under `/admin/v1/` on the operator listener, which answers plain HTTP (not TLS), on `127.0.0.1:9443` unless
`--admin-addr` says otherwise. Every call bears the token the node was started with:

```
export TYTO_ADMIN_TOKEN=...        # the value the node was started with
O=http://127.0.0.1:9443/admin/v1
AUTH="Authorization: Bearer $TYTO_ADMIN_TOKEN"
```

Reads are `GET` and take no body:

| Path | Answers |
|---|---|
| `status` | the run's validity block, as [serve.md](serve.md#read-the-runs-validity) describes; the `seed` the node draws from, in hex, a drawn one included; on a node started with `--roost`, the roost's content digest as `roostDigest`, and its `--roost-revision` label as `roostRevision` when one was given, and `captures`, each sanitized capture of the roost the node has served, by `name` and `digest`, in the order first served; on a node with a controller that can desync, or a dark one that holds desync, a `desync` block too; a `surfaces` block, the state of each surface that has a life of its own, on a node that has one; an `updates` block of the counts of updates under way, refused, or taken with no version set, when any is not nought |
| `updates` | the firmware updates: the images expected, the refusals armed, the runs the node kept (the last 64, and how many older were dropped) with their state, phase and task, and no image or client byte |
| `requests` | the requests the node answered, over every surface, in the order they came: method, path, query, authentication, status, times, and any fault or pin; one that came over IPMI has its times and an `ipmi` member, which holds what `ipmi-requests` lists, and the others empty |
| `redfish-requests` | those of them that came over Redfish alone |
| `ipmi-requests` | those that came over IPMI alone, on a node whose platform serves it at any of its bundles: times, channel, session, level, network function, command, completion code, the length of its data, never the data, and any fault; the time of a request that an `ipmi-latency` fault delayed is the end of its wait, not when it came, or when it was dropped; a request that a fault left neither carried out nor answered has no code; a login and a ping are no requests |
| `clock` | `{"now": ..., "scale": 1}` |
| `protocol/faults` | the faults in force |
| `schedule` | the node's schedule: `{"now", "entries": [...], "dropped"}` (below) |
| `attestation/root` | `{"root": "<PEM>"}`, the test CA's root certificate (a node served with `--test-ca` only) |
| `snapshot` | the machine's and each controller's durable state, and what any controller holds out of step, as JSON (a modelled node only) |

Writes are `POST` with a JSON body, but `controller/session-timeout`, which is `PUT`. Each is an **act**, named by its
operation id: the path below `/admin/v1/` with `/` written as `-`. A scenario names an act by that id; see
[scenarios.md](scenarios.md). The success status is 204 with no body, except where the table says 200 and the answer is
a JSON object.

| Act | Body | Answers | On |
|---|---|---|---|
| `clock-advance` | `{"by": "90s"}`, a duration of at most 24 hours | 200, the clock | any node |
| `clock-scale` | `{"scale": 2}` | 200, the clock | any node |
| `pins-set` | `{"controller", "path", "pointer", "value"}`; for a metric, `metricProperty` and `metricId` | 204 | any node |
| `pins-clear` | the same without `value` | 204 | any node |
| `protocol-faults-add` | `{"kind": ...}` and the members that kind takes | 200, the fault | any node |
| `protocol-faults-clear` | `{"id": 1}` or `{"all": true}` | 204 | any node |
| `desync-arm` | `{"controller", "effect"}`, and optionally `"count"` (1 where left out, 0 for no limit) and `"window": {"after", "for"}` | 200, `{"id": 1}` | modelled, a controller that has `desync` |
| `desync-clear` | `{"id": 1}` or `{"all": true}` | 204 | modelled |
| `update-expect` | `{"sha256": "<64 hex>"}` and either `"sets": {"<kind>.<firmware>": "<version>"}` or `"refuse": "<name>"` | 200, `{"id": 1}` | modelled, a controller that has `firmware-update` |
| `update-expect-clear` | `{"id": 1}` or `{"all": true}` | 204 | modelled, a controller that has `firmware-update` |
| `update-refuse` | `{"form": "<refusal name>"}`, optionally `"controller"`, `"component"`, `"count"` (1 where left out, 0 for no limit) and `"window": {"after", "for"}` | 200, `{"id": 1}` | modelled, a controller that has `firmware-update` |
| `update-refuse-clear` | `{"id": 1}` or `{"all": true}` | 204 | modelled, a controller that has `firmware-update` |
| `update-stall` | `{"phase"}`, one of `transfer`, `verify`, `apply` and `activate`, optionally `"controller"`, `"component"`, `"count"` (1 where left out, 0 for no limit) and `"window": {"after", "for"}` | 200, `{"id": 1}` | modelled, a controller whose `firmware-update` has `phases` |
| `update-stall-clear` | `{"id": 1}` or `{"all": true}` | 204 | modelled, a controller whose `firmware-update` has `phases` |
| `attestation-arm` | `{"part", "symptom"}`, the symptom one of `mismatch`, `missing-certificate` and `recovery` | 204 | modelled, a part a controller's `attestation` names |
| `attestation-clear` | `{"part", "symptom"}` | 204 | modelled, a part a controller's `attestation` names |
| `surface-set` | `{"controller", "surface": "redfish"` or `"ipmi", "state"}` with `state` one of `up`, `stuck`, `crashed`, `restarting` and `stale`, and optionally `"for"` (over zero, at most a day, not with `up` or `restarting`) | 204 | modelled, an exposing controller that has `surface-life` or `load` |
| `controller-session-timeout` | `{"seconds": 600}` | 204 | any node |
| `controller-reset` | `{"controller": "bmc"}` | 204 | modelled |
| `controller-factory-default` | `{"controller": "bmc"}` | 204 | modelled |
| `controller-lockdown` | `{"controller": "bmc"}` | 204 | modelled |
| `controller-unlock` | `{"controller": "bmc"}` | 204 | modelled |
| `controller-reports` | `{"controller": "satellite", "refresh": "stopped"}`; `"running"` resumes | 204 | modelled, a controller that holds metric report entries (409 for one that holds none) |
| `controller-log` | `{"controller": "bmc", "log": "sel", "entry": "note"}`: appends the entry its `event-log` model names, with no cause | 204 | modelled, a controller that has `event-log` (400 for a log or an entry its model does not state, 409 where the log appends nothing: it is full and stops, or its controller is down) |
| `controller-apply-fails` | `{"controller": "bmc", "message": "<id>"}`: the next POST with settings staged applies none, leaving them kept or emptied, and the current settings show the message until an apply succeeds; a `machine-host-clear` of `settings-apply-fails` disarms it | 204 | modelled, a controller whose `staged-settings` states an `applyFailure` with that message (400 otherwise) |
| `machine-button` | `{"computer": "host"}` | 204 | modelled |
| `machine-ac-cycle` | `{"computer": "host"}` | 204 | modelled |
| `machine-ac-loss` | `{"feed": "feed-a"}` | 204 | modelled |
| `machine-ac-restore` | `{"feed": "feed-a"}` | 204 | modelled |
| `machine-reseat` | `{"component": ...}`: with what it carries | 204 | modelled |
| `machine-replace` | `{"component": ..., "serial": ...}`: a new part, seated well, with no fault of the old one's | 204 | modelled |
| `machine-firmware` | `{"component", "firmware", "slot", "version"}` | 204 | modelled |
| `machine-hold` | `{"signal": ..., "value": ...}` | 204 | modelled |
| `machine-release` | `{"signal": ...}`: ends a hold or a freeze, else an offset | 204 | modelled |
| `machine-freeze` | `{"signal": ...}`: holds it at its last reading | 204 | modelled |
| `machine-offset` | `{"signal": ..., "by": "-4.5"}`: adds to each reading the model gives it | 204 | modelled |
| `machine-remove` | `{"component": ...}`: takes it, and what it carries, off the bus until a reseat | 204 | modelled |
| `machine-misseat` | `{"component": ...}`: it and what it carries train their links at most at their width seated badly | 204 | modelled, a part that is in (409 for one out) |
| `machine-link` | `{"component": ..., "width": 4}`: the lanes its link is set to train at, 0 for down | 204 | modelled, a part that is in (409 for one out) |
| `machine-condition` | `{"component": ..., "health": "critical"}`; `"warning"`; `"ok"` ends it | 204 | modelled |
| `machine-os` | `{"computer": "host", "response": "honours"}`; `"ignores"`; `"delays"` with `"delay": "5s"` | 204 | modelled |
| `machine-console-write` | `{"computer": "host", "text": "login: "}`: the host writes it to its serial console | 204 | modelled, a host that runs (409 for one that is off, starting or in a reset) |
| `machine-console` | `{"computer": "host"}`: the host reads what was typed to its serial console, which no later read gives | 200, `{"text": "..."}`, with the bytes as `base64` too where they are not UTF-8 | modelled |
| `machine-host-fault` | `{"computer": "host", "fault": ...}`: `post-hang` with `"state"`, a POST state it holds at; `settings-unconsumed`; `override-ignored-once`, whose ignored boot no Redfish resource shows, only the `boot-ignored` item of a snapshot's machine state; `no-bootable-device`, on a host that states `noBoot` | 204 | modelled, a host with a POST |
| `machine-host-clear` | `{"computer": "host", "fault": ...}`: a host fault, or `settings-apply-fails` | 204 | modelled, a host with a POST; for `settings-apply-fails`, a host whose settings may fail to apply (400 otherwise) |
| `level` | `{"bundle": "b2"}` | 204 | a modelled node serving a platform tree's own capture |
| `schedule-add` | `{"after": "5m", "act": ..., "body": {...}}` | 200, `{"id": 1, "due": ...}` | any node |
| `schedule-clear` | `{"id": 1}` or `{"all": true}` | 204 | any node |

`level` is not a machine act: it moves the node to another bundle of its platform tree. A node serving a capture of its own
(`--replay`, with `--platform` or without it), and a node of several identities (`--count` above 1, or a `--deployment-id`),
have no such route.

`controller-reports` with `stopped` is a controller whose report service hangs: its metric report entries keep the values
and `Timestamp`s they held, with nothing to mark them stale, while the machine and every other read move on. An entry
captured with no `Timestamp` is read live and does not stop. `running` takes the entries up again from the first refresh
due after it, never one missed, nor one due at that very instant. A reboot of the controller restarts its report
service, so these end a stop: `controller-reset`, `controller-factory-default`, a client's own `Manager.Reset`, an AC loss
or cycle, a move to another level, and the node's own restart after a panic; a restore ends it too, and no snapshot holds
one. On a relayed controller down after a panic the act is taken, 204, and changes nothing a client sees: the controller
stays down, and the `controller-reset` that brings it back ends the stop.

A link shows the width set, capped by the faults standing on its part: none while the part is out, its width seated badly
while it sits badly; a reseat sets the width back to the link's own. An offset set under a hold or a freeze shows once a
`machine-release` ends the hold; a second release ends the offset. An offset the signal's range cannot take, such as one
that could drive it past the largest number it can be written as, is refused 400, and so is one written with a leading
zero or as `-0`.

A computer has a serial console: the bytes its host writes to it, and the bytes typed to the host. With no host behind
it, you are the host. The console keeps the last 64 KiB written, through the host's power, its resets, a loss of AC and a
controller's reset. The host holds 4 KiB typed and not yet read, and takes no more until you read it. A host that is not
running takes nothing typed, and one that powers off, resets or loses its AC loses what it had not read. A scheduled
`machine-console` reads what was typed and discards it. A `text` is UTF-8 in JSON, so write a control character as its
escape: `"\r\n"`, `"\u001b[0m"`.

`restore` is a write that is no act: `POST /admin/v1/restore` takes a snapshot as its body and answers 204.

"Modelled" means a node served with `--platform`. On a node that only replays a capture those routes are not there, and
the API answers 404. The names in a body, such as `host`, `feed-a` and `bmc`, are the ones the platform tree gives; the
values above are those of the test roost's `boot` platform. A string member is never empty and a member the act does not
list is refused. Each kind of fault takes its own members, listed in [operator-api.json](../reference/operator-api.json).

## Worked examples

These ran against `tyto serve --roost testing/roost --platform boot`, with the account `admin` of the accounts file.
`R` is the Redfish address.

```
R=https://127.0.0.1:8443
power() { curl -sk -u admin:example-password-1 $R/redfish/v1/Systems/1 | grep -o '"PowerState":"[A-Za-z]*"'; }
```

### Advance the clock

The node runs on its own clock, which you can step. Every timer in the model, such as a controller's boot or a host's power
delay, runs on it. `by` is a Go duration, a positive one of at most 24 hours.

```
$ curl -s -H "$AUTH" -d '{"by": "90s"}' $O/clock/advance
{"now":"2026-12-08T15:00:45.61057431-05:00","scale":1}
```

`clock-scale` makes the clock run faster, or slower, than the wall: `{"scale": 2}` doubles it.

### Press a machine's button

The power button toggles the computer. It does not finish at once: the host takes the power delay of its model, and the
clock has to pass it.

```
$ power
"PowerState":"On"
$ curl -s -o /dev/null -w '%{http_code}\n' -H "$AUTH" -d '{"computer": "host"}' $O/machine/button
204
$ power
"PowerState":"PoweringOff"
$ curl -s -H "$AUTH" -d '{"by": "10s"}' $O/clock/advance >/dev/null
$ power
"PowerState":"Off"
```

A body that names a computer the machine does not have is refused: `{"computer": "nope"}` answers 400.

### Take a snapshot and restore it

A snapshot is the machine's state and each controller's durable state, a dark one's included, and, where a controller
desyncs, what it holds out of step with the machine (below). A restore puts all of them back together, or refuses and
changes nothing, and drops every pin.

A snapshot bears secrets: each account's password digest, BIOS settings as they were staged or applied, passwords
included, and, where a certificate was replaced, the replacement's private key in clear PEM. Keep a snapshot file as
you would keep that key.

Where the BMC's set states `ipmi`, at any bundle of the platform's tree, the node gives each account an IPMI user id, and
holds its password itself beside the digest, as IPMI over LAN needs it. The snapshot holds the id, what IPMI set of the
account's access, and only that there was a password. So after a restore an account keeps its Redfish login, but one that
was created, or whose password was changed, while the node ran can no longer log in over IPMI until its password is set
again. An account with its password of the accounts file is not affected. A restart of the controllers, and a move between
bundles, by way of one that serves no IPMI too, keep every id and password.

IPMI takes a user name of at most 16 bytes and a password of at most 20. An account over either is accepted, the accounts
file's too, and logs in over Redfish alone. At a bundle that serves IPMI, `status` lists each account that cannot log in
over IPMI, for its name, its password or a restore, as a `no-ipmi-login` divergence with the reason.

Where the family keeps IPMI's users in a table of their own, all of this is said of those users. The snapshot holds them
beside the accounts, at a bundle that serves no IPMI too, the status lists one as `IPMI user <id>`, and of a password set
over Redfish the node holds the digest alone.

A restore ends every IPMI session. So does a restart of the controller, a `replace` that brings back the part holding its
image, and a move between bundles.

The machine here is off, as the button example left it. Take a snapshot, power it on, then restore:

```
$ curl -s -H "$AUTH" $O/snapshot -o snap.json
$ curl -s -H "$AUTH" -d '{"computer": "host"}' $O/machine/button
$ curl -s -H "$AUTH" -d '{"by": "30s"}' $O/clock/advance >/dev/null
$ power
"PowerState":"On"
$ curl -s -o /dev/null -w '%{http_code}\n' -H "$AUTH" --data-binary @snap.json $O/restore
204
$ power
"PowerState":"Off"
```

A restore is one instant to the node's clients: the requests under way are answered first, on the state before it,
and those that come while it waits for them wait too, then are answered on the state it restored, or on the old one
where it is refused. The one exception is a request whose body is still streaming in, such as a firmware upload: it is
cut, as at a move, so that a slow client never holds the restore up. A snapshot the node refuses is refused before
that: it waits for nothing and cuts nothing. The operator API stays open meanwhile, so a request waiting on the node
clock can be let through with a `clock/advance`.

A restore gives the machine as it was at the snapshot, resumed at the node's own now, which may be earlier or later
than the snapshot's: a node started afresh, or another run, takes it all the same. What was pending keeps what was left
of it at the snapshot: a timer of the machine, an account's lock and its window of failed logins, a desync rule's
window and its deferred effects. History keeps its instants: a metric report entry's date, and when a desync effect
applied or was refused. On a clock behind the snapshot that history is dated after now, as on a BMC whose clock was
set back, and a report entry takes its next refresh at the node's now.

A snapshot holds nothing of a console. A restore drops what was typed and not read, and leaves what the host wrote.

On a node that does not model a machine, such as a replay, the machine and controller routes (all but
`controller/session-timeout`), `snapshot` and `restore` answer 404.

### Move to another bundle

A node serves one bundle of its platform tree, the tree's only one or the one `--bundle` names. `level` moves it to another,
as a firmware update that took the machine to the other bundle's combination would, and the node is at that bundle when
the call answers 204. It serves on the same addresses throughout, and the capture it serves is the bundle's own: the one the
tree's exposing set references.

This one ran against `tyto serve --roost testing/roost --platform levels --bundle b1`:

```
$ curl -s -H "$AUTH" -d '{"bundle": "b2"}' $O/level -w '%{http_code}\n'
204
```

The move is one step to the Redfish clients. The requests under way when the call comes are answered first, at the old
bundle, and the state is taken after them. A request that comes during the move waits for it: once the node has moved,
its connection is closed unanswered, and the client reconnects to the new bundle; where the move fails, it is answered at
the old bundle in its session. A call that names the bundle the node is at answers 204 and changes nothing. Where the
tree has a `firmware-steps.yaml`, a bundle it does not let follow the one the node is at answers 409 and changes
nothing; the node's start is not judged.

The move leaves the active slots of each firmware the new bundle's `components` state holding the versions it states, as
a node started at that bundle holds them.

A node also moves itself. When a firmware slot becomes active, whether a controller's reset realised it, `machine/firmware`
wrote it or a `restore` brought it back, the node moves to the one bundle whose `components` versions are the machine's
active ones, by the same move and with the same effects, and the firmware steps never judge it: the machine holds what
it holds. Where no bundle or several state those versions it stays, and `status` lists the versions the machine holds
as a combination no capture was taken in. Where the move fails it stays too, and `status` lists them as ones that the move
to their bundle failed for. A move that failed because the controllers crashed is made once they restart; any other is
made again only once the versions change.

An act, an advance or a restore that makes a firmware slot active is answered once the node has moved, where it moves.
There are two exceptions. An act made while a move waits for the requests under way is answered at once, and the node
moves once that move ends. An act the schedule fires inside an advance is followed by the node in the background, so
that the advance goes on, and the advance is answered once the node has followed it, unless a move then waits for a
request. The act's own move waits for the requests under way, as a `level` call does: a request waiting on the node
clock holds the act until a `clock/advance` lets it through.

The operator API goes on while a move waits for the requests under way, so that a request waiting on the node clock can
be let through with a `clock/advance`; once the move takes the state, the operator's other calls wait for it to end.
An act made while the move waits, such as a `desync-arm` or a session timeout, takes effect at the new bundle. A second
`level` call waits for the first.

What the move keeps and what it loses:

- Kept: the machine's state (its power, its firmware slots but the active ones the new bundle states, anything an act
  set), its consoles, each controller's durable state and
  what it holds out of step with the machine (its armed entries and deferred effects, which land at their events at the
  new bundle, as below; its counts of attempts, its refused landings and the values it believes only for the rules
  the new bundle has, so that a value believed by a rule the new bundle lacks reads true again), a controller's boot
  under way (a BMC that was booting boots on for the rest of its boot), a
  relayed controller down after a panic (down until a `controller/reset`), the request logs, the clock, the node's
  identity and accounts, the faults in force, the session timeout the operator set, and the failures and unmodelled
  writes `status` lists.
- Lost, as in a restart of the controllers: every session and every pin.
- A controller the new bundle does not serve is dark: `status` lists it under `dark`, and the node holds its durable
  state aside, and what it holds out of step, in its snapshots too. `status` lists a dark controller's desync under its
  name, and `desync/clear` reaches its entries. A move to a bundle that serves it again gives that state back.
- `status` then reads as the new bundle's node: its fixtures, its sources, and the `unvalidated` row where no capture
  was taken in the machine's combination.

A bundle the tree lacks, or one whose start the roost refuses, answers 400. A bundle that cannot hold the node's state
answers 409: the machine's state does not fit its hardware, or a controller's state does not fit the controller it runs
there, such as an armed entry or a deferred effect of a desync rule the new bundle lacks; the counts, the refused
landings and the believed values of such a rule never refuse a move. Any other failure, such as a snapshot that cannot
be taken or a panic of the controllers while the move waits for the requests under way, answers 500. Whatever refuses
it, the node is as it was, sessions included.

### Lose the AC

The controllers are powered by the machine. `machine-ac-loss` takes the AC from a feed: the computers lose their power,
and the controllers go dark with them. While the AC is lost the BMC answers nothing at all: it drops every connection
unanswered, a write or a login included, and every session ends. `machine-ac-restore` brings the AC back; the computers
stay off, and each controller boots as after its reset, for the boot its platform's wiring gives (30 seconds where it
gives none), so advance the clock past it before the next read. Log in again: the sessions from before the loss are gone.
`machine-ac-cycle` is a loss and a return in one instant: the controllers lose their sessions and boot. A write under
way when the AC changes lands before the change, and one still waiting is dropped; only a read already under way may
be answered across it.

A snapshot taken while the AC is lost restores with the controllers dark; one taken with AC restores them up, with no
boot.

### Schedule an act

A schedule holds acts ahead of time. `schedule-add` takes the wait, the name of an act and the body that act takes, and the
node makes the act when the wait has run on its clock, as if you had called it then:

```
$ curl -s -H "$AUTH" -d '{"after": "5m", "act": "machine-ac-loss", "body": {"feed": "feed-a"}}' $O/schedule/add
{"id":1,"due":"2026-03-04T12:05:00Z"}
```

The wait counts from the call, on the node clock: wall time unless you advance or rescale the clock, and then the schedule
follows it. A `clock-advance` past an entry's due instant is made in steps, so the act sees the clock at that instant, not at the
end of the advance, and what it starts (the boot after a `machine-ac-restore`) counts from there. An entry falls due whatever
the controllers are doing: a `machine-ac-restore` fires while the AC is off, which is when it is wanted.

`schedule` lists the entries by due, then id, each with its `state`: `pending`, `fired`, `failed` or `cancelled`. A fired or
failed entry carries `status`, what its act answered, and `at`, the node time it fired at. An entry's act is the call
from outside, so it is held to the same rules: a body the act refuses is refused when it is added, and an act the node
does not hold (a machine act on a node that replays) is too. An act that answers outside 2xx fails the entry, which is
never tried again, and the entries after it still fire. The node logs one line for it, with the entry, the act and the
status, never the body, and `status` counts it as `scheduleFailed` in the run's validity block, left out while none has
failed. `schedule-clear` with an id cancels a pending entry, and with `{"all": true}` every pending one; an entry that has
fired or been cancelled is a 409, and an id the node does not know a 400.

An entry may not be a `clock-advance`, a `schedule-add` or a `schedule-clear`, which would fire inside what fires them. An
entry that is a `level` makes the move as the same call from outside does: it waits for the requests under way, and the
operator's other acts and advances go on while it waits. The node fires one entry at a time, so while it waits an
advance may return before the entries due within it have fired: they fire once the move is done, at the clock as it then
reads. An entry with a wait of `0s` has been made when its `schedule-add` answers, so a step after it sees what it did; it
is made as any entry is, one at a time, so the add waits for an entry being made before it, and for its own act (a
`level` for the requests under way, as the call from outside does). The most is 256 entries pending, each
`schedule-add` within an act's 4 KiB with the entry's body in it, and a wait of none to 720 hours that falls due within
the year 9999; the 256 newest finished entries are kept, and `dropped` counts those given up. The schedule is the
node's, not a life's: a restart after a crash or a move to another level leaves it as it is, a snapshot neither holds
it nor changes it, and a `restore` leaves it alone. A node that is stopped fires nothing, one closed before it serves included.

### A fault, for one answer

A fault changes how the node answers a request that matches it. This one answers the next read of the Systems collection
with 503, once:

```
$ curl -s -H "$AUTH" -d '{"kind": "status", "status": 503, "path": "/redfish/v1/Systems", "count": 1}' \
      $O/protocol/faults/add
{"id":1,"kind":"status","path":"/redfish/v1/Systems","probability":1,"count":1,"status":503,"body":"error",...}
```

The first read of `/redfish/v1/Systems` after that answers 503, and the next answers as before. `requests` marks the request
the fault changed. `protocol/faults/clear` with `{"all": true}` removes the rest.

A `status` fault answers from where it sits: on the controller that answers its path. One on a path a relayed controller
answers cannot answer while that controller is down or booting, or its relay is shut: the read gets the BMC's not-ready
form, as any read does then, and the fault keeps its count. One on a path the BMC answers answers whatever the relay's
state.

The kinds that begin with `ipmi-` are of IPMI over LAN, and the others of Redfish: a fault never touches the other
surface. On a node whose platform serves no IPMI at any of its bundles, adding one is a 400. One of IPMI matches by
`netFn` and `command`, as numbers, in a session or out of one, but for `ipmi-expire`, which matches in a session alone;
`netFn` alone matches each command of the function, and with neither every request matches. This one loses the answer of
the next Get Session Info:

```
$ curl -s -H "$AUTH" -d '{"kind": "ipmi-drop", "netFn": 6, "command": 61, "count": 1}' $O/protocol/faults/add
```

| Kind | What it does | Is the command carried out? |
|---|---|---|
| `ipmi-latency` | has the request wait for `delay` on the node's clock | after the wait, as its session, its level and the surface are then |
| `ipmi-drop` | loses the answer | yes |
| `ipmi-code` | answers with the completion code `code` and no data | no, and no privilege level is asked of the session |
| `ipmi-truncate` | cuts the answer after `bytes` of data, 0 by default, or before its last byte where it has no more; one without data loses its completion code. The packet and its checksums are right for what is left | yes |
| `ipmi-expire` | ends the session the request came in, which gets no answer; a request outside a session is not matched, and uses none of its `count` | no |

The messages that open a session (Open Session and RAKP) and a ping are no requests, so no fault matches them; Get Channel
Authentication Capabilities and the other commands that come before a session are. A `delay` of the session timeout or
more outlasts the session, so its request is lost, unless another keeps the session open. At most 256 requests wait at
once; one more is dropped, with no row in `ipmi-requests`, and the fault keeps its count.

A request that waits is dropped as the service that holds it ends: as its surface crashes or restarts, cleanly or not, or
as the controller resets. Where IPMI over LAN is turned off it goes with the next datagram that comes, or at the end of its
wait. Its count stays used, and it has a row without a code. One that waits as the node moves to another level, or restarts
after a panic, has no row.

### Desync: a controller that reports state out of step

A controller whose set has the `desync` capability can answer success to a write or an action and then not do it, or
do it at a later event, as the set's rules say ([capabilities.md](../reference/capabilities.md#desync)). The machine keeps
the truth, and the controller reports it unless a rule says it reports the value that was asked. `desync-arm` makes the
next attempt of an effect desync, as the rule for it says:

```
$ curl -s -H "$AUTH" -d '{"controller": "bmc", "effect": "boot-order"}' $O/desync/arm
{"id":1}
```

The next write of the boot order is answered as done. `status` then holds a `desync` block: for each controller what is
armed, what is deferred and until which event, each value the controller reports otherwise than the machine holds it,
with the cause, and each deferred effect the machine refused when its event came. A key the machine has not held yet,
such as a boot order nothing has written, shows a `truth` of null. While a surface is stale, the rows of `desync` for
its controller, and for each controller it relays, list what that controller shows through the surface apart from the
truth, in key order, from its copy against the machine as it stands, each with the surface's name. Each of them has a
block while the surface is stale, and the controller whose surface it is has one whether or not it can desync. A row the
controller's own belief explains, because the copy holds that belief's value, carries the belief's cause. Any other has
`"by": "stale"` and the instant the copy was taken as `at`, which setting the surface stale again does not move, with no
`effect` or `outcome`. Readings that move make many rows; the first 256 of each controller are listed, and `unlisted`
counts the rest. What a controller holds of its own, such as a setting it stores, is no key of the machine's and has no
row. A surface that is not stale adds no rows. `desync/clear` removes an armed entry by its id, or all of them, and with
all of them the counts of attempts, the dropped and overflow counts and the refused landings; a deferred write is not
cleared. It lands at its event, as the event happens and before anything after it, whether or not anyone looks: status,
a snapshot and every other controller see it at once. A later write the controller makes to the same key, which the
machine takes, supersedes it and ends what the controller believed of that key. A snapshot holds the armed entries, the
deferred effects and what each controller believes, and a restore puts them back, each instant moved by as much as the
clock has since the save; a snapshot of a node that never desynced holds no `desync` member. An effect the machine would
refuse is refused as before and uses up nothing. Arming an effect of a controller that has no `desync` is a 409. Start
the node with `--seed` to repeat a `probability` pattern; `status` reports the seed of every run, so copying it into
`--seed` repeats a run that drew its own.

### Surface life

A controller whose set has the `surface-life` capability has a Redfish service that can be stuck, crashed or restarting,
by `surface-set` or by its triggers. A stuck service keeps the socket open and answers nothing: a connection is taken by
the kernel and a request waits, on the connection, until the service is up again. A crashed or restarting one refuses
connections on Linux, as a closed port does, and keeps its port meanwhile: a second tyto, or any program that binds the
port without sharing it, is refused it. Elsewhere, and wherever the port cannot be kept, a crashed service accepts each
connection and resets it, and the node's log says so. Two runs started at the same instant on one named port can both
bind it: the kernel offers no atomic guard against that. A request that waits counts among the connections the service
is open to, so a stuck service can fill its cap. A request met while stuck or crashed uses none of a protocol fault's
count. A reset of the controller, an AC cycle or loss, a restore, a move to another level, the node's own restart after
a panic, and a `replace` that brings back the part holding the controller's own image after a flash left it dark each
end the state, and `surface-set` on a controller whose own image is dark is a 409, and a held connection is reset where
the service restarted meanwhile. A shutdown, a reset or a move to another level never waits on a held request. `status`
lists each surface with its state, when it began, when it ends of itself and what began it.

The service holds its sessions in memory and saves them as it exits cleanly. So a crash, however it came, ends every
Redfish session, and a login then under way opens none. So does a restart that ends a hang, set over `stuck` or at the end
of its `for`, since a hung process is killed and saves nothing; `up` set over `stuck` lets the same process go on, with
its sessions. `restarting` set on a service that is not stuck is a clean restart and keeps them, idling on the node clock
meanwhile. A reset of the controller ends them too, unless its set has the `reset-keeps-sessions` capability, which names
[the reboots that end them all the same](../reference/capabilities.md#reset-keeps-sessions). Accounts, settings and event
subscriptions outlast a crash of the service.

A stale service answers every read, a query included, from a copy of what its controller and the controllers it relays
held when it went stale, and shows nothing the machine did since: not the power, a reading, a replaced part, the metric
report entries, nor an answer a relayed controller would give. Nor does it show what a controller took for its own
since: a setting it stores, the identify state, whichever surface set it, an entry its log took or lost, a Task or how
far it has come, or an event subscription. A relayed controller that desyncs answers from its own copy, with what it
believed then; one that does not answers from the machine as it stood. A query the family answers after a delay is
answered from the copy as the service holds it once the delay is over. A metric report entry past the copy's bounds
shows the value its key held in the copy, with the stamp it was captured with. Answers are dated by the controller's clock, and
sessions, accounts and the request log stay live. So does what the operator sets: a pin, and an armed attestation
symptom. Events go on to the subscriptions the controller has, and the event stream opens and goes on. A relayed
controller that is down, or that its load has stopped, answers as not ready. A write through a stale service is taken by
the machine and its controller as a live one is, and a read of it through the same service shows the old value until the
service is up again. What is so written holds at once, though the service shows the old value: an account policy, a
session timeout, the certificate that new connections get, or IPMI over LAN switched off. A write under way as the
service goes stale may show in part, and the Task or the subscription that a write makes is not found at its `Location`
until then. A write is judged by what the controller holds, so once the resource has changed, a write under an
`If-Match` taken from a read of a stale service is refused in the family's precondition form, where the family states
one. A state set again while stale keeps the copy it holds. The copy ends with the state, after its `for` where it has
one, or by an act or a reset of the controller, and the service then shows the machine as it is.

Where the set's `surface-life` names `ipmi`, the controller's IPMI service has a life of its own too, set by
`surface-set` with `"surface": "ipmi"`, and neither service's state touches the other. A stuck one reads each datagram
and drops it. A crashed or restarting one refuses them on Linux where the kernel lets it, as a closed port does (ICMP
port unreachable), and elsewhere drops them: on kernels before about 5.10, refusing needs a privilege. A crash or a
restart ends every IPMI session and no Redfish one. It shares its controller's fate: it answers
nothing while the controller is down, or while the controller's load has left all of it stuck.

A stale one answers the user and channel commands, Get Device ID, Get Chassis Status, Get System Boot Options, Get LAN
Configuration Parameters and the commands of the sensors and of the FRU devices from a copy of what they show, taken as it
went stale. The channel is open or shut to messages, and limits its sessions, as the copy has it. Logins, passwords, Test
Password and whether a session still stands are judged by the accounts as they are, as over a stale Redfish service. A
write or a control over IPMI reaches the controller as a live one does, so Redfish shows it at once, while IPMI shows the
old value until the state ends. Serial over LAN shows the output that the host had written by then, and goes on with the
rest once the state ends; what is typed reaches the host as it is, at once. Where the family has `solNotices`, what the console
is told of the host's power is as the surface went stale. A console activated meanwhile shows nothing until the state ends, and then all that
the host wrote since the surface went stale. A lowered channel limit is no exception: it holds no session and no login
until then, and all of them from then on. Sessions stay open as the surface goes stale and as it catches up. `status`
lists no `desync` row for it.

Its triggers count requests, or the sessions open at once. A request is what `ipmi-requests` lists, so a login, a ping and
a datagram that is dropped count for nothing. The request or the login that takes the load over its count meets the new
state: where that answers nothing, it has no answer, no row and no fault.

### Change accounts over IPMI

A platform that serves IPMI over LAN has one set of accounts, unless its family gives IPMI [a user table of its
own](#where-ipmi-has-users-of-its-own). An IPMI user is a Redfish account, in either direction, and a change over one surface
holds on the other at once. User 1 is the null user, which is disabled and stays so; 2 to 17 are the
accounts. These commands need the administrator's level, except where the table says otherwise:

| Command | What it does |
|---|---|
| Get Channel Info, Get Channel Access | tell of the LAN channel and its access; a user may ask |
| Get User Access | a user's access, and the counts of users; an operator may ask |
| Get User Name | the first 16 bytes of the account's name, or zeros for an id without a user; an operator may ask |
| Set User Name | renames an account that a client made, and ends its sessions; no name deletes it. On an id without a user it makes an account of the role at the lowest level, disabled, without a password and with messaging off, so that it logs in over IPMI once Set User Access turns that on. One made over Redfish has it on. The name that Get User Name gives changes nothing when written back, cut or not |
| Set User Password | sets a password of 16 or 20 bytes, under the account policy, and ends the account's sessions as a Redfish write does; tests one; enables or disables the account, which Redfish shows as `Enabled` |
| Set User Access | gives the account the role that the family maps to the level. Where no role has the level, or several do, it is refused. The account's Redfish sessions stay open and have the new role from their next request; its IPMI sessions are lowered where the new level is lower, and never raised. With messaging off the account has no login over IPMI, and Redfish is unchanged |
| Set Channel Access | sets whether the channel takes messages, and its highest level |

An account that the node was started with keeps its name and its role, and no client deletes it, over either surface: a
Set User Access that would give it another role changes nothing. It can be disabled, the last administrator too. Over
Redfish no request deletes the account whose token or password it carries either: it is answered as one that the role does
not allow.

A write is refused in lockdown. One that waits behind other writes is judged again as its turn comes: where its session
has ended by then, as its account was deleted, disabled or given another password, or the controller restarted, it changes
nothing and has no answer, and where the session was lowered below the command's level it is refused for that. Setting the
password that an account has succeeds and ends nothing, unless the family says otherwise. A test of a password is no
login, and does not count towards the lockout.

#### Where IPMI has users of its own

The `IPMI users` row of the status says `split` where the family has it so. The table starts with the accounts that the node
was started with, and from then on no command here changes a Redfish account or ends a session of one, and no Redfish
request changes a user. The commands work as above, but for these:

- Set User Name makes a user without access, disabled and with messaging off: give it a level with Set User Access. Its name
  may be one that a Redfish account has.
- Set User Access gives a user any level, whatever the family's roles have.
- Failed logins count and lock on the surface that they came over, those over IPMI only where the family's `lockout` says so.
  The account policy that Redfish shows holds for both.

A user that the node was started with keeps its name and its level here too, and a factory default puts both tables back.

#### The channel

The channel has two settings. The one in force is put back to the one that is kept by every reset of the host, one that
its OS carries out included, or its power going off, and by a restart of the controller, a move between bundles, a crash
or a restore. The one that is kept outlasts all of these, and a snapshot holds it once a client has set it. A factory
default puts both back to what the platform states.

A channel with messaging disabled answers a ping and nothing else outside a session: no login is taken. Sessions already
open go on, and an administrator's can enable it again. With none open, where only the setting in force was disabled, restart
the host over Redfish, or restart the controller:

```
curl -s -H "$AUTH" -d '{"controller": "bmc"}' $O/controller/reset
```

Where the kept setting was disabled too, only a factory default or a restore of a snapshot from before brings it back.

### Control the machine over IPMI

| Command | Level | What it does |
|---|---|---|
| Get Device ID | user | gives the numbers that the family states, or zeros, and the version of the controller's firmware, that of the one the set names where it has several |
| Cold Reset | administrator | restarts the controller, as below |
| Warm Reset | administrator | the same, where the family states `warmReset`; elsewhere it is not served (C1h) |
| Get Watchdog Timer | user | always a timer that is stopped: none can be set |
| Get Chassis Status | user | the power as the controller has it, which is what Redfish's `PowerState` says at that instant; the restore policy; whether the AC failed, or the system was put on over IPMI; and the identify state |
| Chassis Control | operator | power down, power up, power cycle, hard reset, diagnostic interrupt and soft shutdown |
| Chassis Identify | operator | has the chassis show itself for a number of seconds, 15 where none is given, or until it is told otherwise |
| Set System Boot Options, Get System Boot Options | operator | set and read the boot flags, and the parameters that go with them, as [below](#the-boot-flags) |

A Chassis Control does to the machine what a Redfish reset of the same act does, in the same time. The set says which act
each control is, and the status lists them. The code 00h means that the machine took it, not that it is done. What the machine
already is, it stays: power up when it is on, and power down, a hard reset, a diagnostic interrupt or a soft shutdown when it
is off, answer 00h and change nothing. A power cycle when it is off does nothing either, whatever act the set has it do, but
has the family's code for `state`, D5h by default. So has a control that a power constraint or a transition under way refuses,
and one under an update that locks the controller's writes has its code for `busy`. Lockdown leaves every control open, as it
does a Redfish reset of the system.

A Cold Reset is answered first. The controller then restarts, as for the `GracefulRestart` of its Redfish manager: the host's
power and its signals go on, every IPMI session ends, and every Redfish session too but on a set with
[`reset-keeps-sessions`](../reference/capabilities.md#reset-keeps-sessions). It brings back a Redfish service that is stuck,
by an act or by a load scoped to the surface. Where a load has left all of the controller stuck it has no answer, like any
other reset that a client can ask for. Lockdown refuses it with the code for `state`, as it refuses the Redfish reset of the
manager, and so does an update that locks the manager's reset, with the code for `busy`.

Get Chassis Status reports no fault, no intrusion and no disabled button, whatever faults stand on the machine. The last
power event is unknown, and its bits clear, after a restart of the node's controller by a crash, a move between bundles or
a restore.

Where the set's `identify` names a place, Redfish shows the identify state there, and Get Chassis Status has it lit only while
the place holds the value for that. A lockdown leaves Chassis Identify open, and a PATCH of that place alone. What becomes of
it:

| | An identify for a time | One without an end |
|---|---|---|
| A write of the place over Redfish | ended | takes the value written |
| A restart or a crash of the controller, a move between bundles | ended | stays where Redfish can write the place, as that write would; ended elsewhere |
| A snapshot and its restore | never in a snapshot, ended by a restore | as the snapshot has the place; ended where Redfish cannot write it |

Where the set names no place, Get Chassis Status alone shows it, and the status lists an `ipmi-only` divergence.

#### The boot flags

The boot flags, parameter 5, are the controller's boot override, the one that Redfish shows under `Boot`. A write over
either surface shows on both, unless the set [splits the stores](#where-ipmi-has-a-boot-store-of-its-own). A Set passes what
a PATCH of the override does: lockdown refuses it with the family's code for `state`, an update that locks the controller's
writes with its code for `busy`, and what the set or the capture does not take with its code for `field`, CCh by default.

| Boot flags | The override |
|---|---|
| not valid | `BootSourceOverrideEnabled` is `Disabled`, and no boot takes them. They read back as for the next boot alone, persistent or not, as `Disabled` has no word for that. A Set of these writes the target and the mode too; where the override does not take them, it disables the override and leaves them as they were |
| valid, for the next boot alone | `Once` |
| valid, persistent | `Continuous` |
| legacy, EFI | `BootSourceOverrideMode` is `Legacy`, `UEFI`. Where the override takes one mode alone, the bit says nothing: that mode is set, and reads back |
| device 0, 1, 2, 4, 5, 6 | `BootSourceOverrideTarget` is `None`, `Pxe`, `Hdd`, `Diags`, `Cd`, `BiosSetup` |
| device 15 | `Usb`, or `Floppy` where that alone is taken; both read as 15 |

The override has no word for the other devices, as the disk in safe mode (3) and the media that the controller redirects (7, 8, 9
and 11). A Set of one is answered with 00h and writes the rest of the flags, valid or not, the EFI bit included; the target
stays as it was. That is a trap: a client that asks for a safe mode once arms the device that stood before, which is none
where a boot took the last flags. A device that the override has a word for and does not take is refused with the code for
`field`. A target that has no device, such as `UefiTarget`, reads as device 0, with the valid bit as the override has it.

The flags may ask for more, with which neither the controller nor the boot does anything. A CMOS clear and a verbosity read
back as they were set, until the boot that takes the flags, their expiry, another Set or a PATCH of the override. The CMOS clear
goes where the flags go, over a restart, a loss of AC, a crash, a move, and a snapshot and its restore; the verbosity outlasts
none of them. Where a [desync rule](../reference/capabilities.md#desync) loses a Set or puts it off, both stay those of the
flags that stand, unless the rule reports what was asked; they come with a Set that lands late. The rest is taken and reads
as zero: a locked keyboard, reset, power or sleep button, a blank screen, console redirection, progress traps, a password bypass, the shared
mode and the mux setting of the serial port, a device instance. A reserved bit, a reserved value and a mux setting that
IPMI does not define are refused with the code for `field`.

The other parameters are what the controller alone holds, and Redfish shows none of them:

- 0, set in progress: 0 or 1. A Set of 1 where it is 1 has the code 81h. The commit, 2, has the code 81h always, and
  does nothing. A restart of the computer puts it at 0.
- 3, what keeps the flags valid. Its bits read back as they were set, and do nothing unless the flags
  [expire](#where-boot-flags-expire).
- 4, the boot info acknowledge: the bits that its mask names are set.

A Set without data marks a parameter as locked or invalid, or takes the mark off. Get shows the mark, and it does nothing
else. Any other parameter has the code 80h, and so has each of these where the family's `unservedBootOptions` lists it, and
all of them where the controller writes no boot override: the `IPMI boot store` row of the status says so.

The flags stay as they are until a boot takes them or a client writes them, over a restart of the controller, a loss of AC, a
crash and a snapshot, as a setting of the controller does. A boot takes those for the next boot alone, whichever surface set
them: they are then no longer valid and of no device, the override is `Disabled`, and its target `None`. A factory default
leaves an override that either surface set the same way, whether or not a boot ever took one. The mode stays each time. An
override that nothing ever set stays as captured. Where the stores are split, a factory default empties the one that no boot
takes, its mode too, and it shows what was captured.

Any boot takes the flags, whoever asked for it, as the host's firmware would: a reset over Redfish and the power button do as a
Chassis Control does. The IPMI specification has it otherwise: the controller would clear the valid bit at a reset or a power
cycle that no Chassis Control asked for.

A restart, a crash, a move and a restore each put parameters 0, 3 and 4, and the marks, back to zero.

##### Where boot flags expire

With `bootFlagsExpire: {value: true, from: manual}` in the family, the controller clears the valid bit where no boot begins
within 60 seconds of node time after a Set of valid flags, and Redfish shows `Disabled`. That is no write of the override
that a [desync rule](../reference/capabilities.md#desync) counts or loses. Bit 3 of parameter 3 then keeps the flags: while
it is set no countdown clears them, and a Set without it begins the countdown of flags that IPMI set. This becomes of the
countdown and of those flags:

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
| A crash of the controller, a move between bundles | goes on with what it had left | as they were; a bundle that serves no IPMI boot flags, or whose flags never expire, drops the countdown and keeps the flags |
| A snapshot and its restore | goes on from what it had left when the snapshot was taken | as the snapshot has them |

Flags set at a level whose family never expires them have no countdown after a move to one whose family does, until a Set of the
flags there begins one, and a restart and a loss of AC there leave them.

Flags that parameter 3 kept over a crash, a move or a restore still have no countdown, until a Set of parameter 3 without bit
3 begins one.

##### Where IPMI has a boot store of its own

The `IPMI boot store` row of the status says whether the set splits the stores, and which one a boot takes, as in `split, a
boot takes IPMI's`. Then each surface shows and writes its own, and a boot leaves the other as it was. The one that no boot
takes starts empty, as `Disabled`, and only the controller holds it: it goes on over a restart, a crash and a snapshot, a
factory default empties it, and so does a move to a bundle whose set does not split the stores alike. `BootOrder` stays one
for both. A countdown is of the flags that IPMI has. A write of the store that no boot takes never reaches the
machine, so an armed `boot-override` of a desync neither loses it nor is used up by it.

### Read and set the LAN configuration over IPMI

| Command | Level | What it does |
|---|---|---|
| Get LAN Configuration Parameters | operator | reads a parameter, or the revision of the parameters alone |
| Set LAN Configuration Parameters | administrator | sets a parameter that the set says is settable |

The address, the mask, the gateway, the MAC, the VLAN and the source of the address are by default what Redfish shows of the
first address of the first `EthernetInterface` of the controller's manager, and none is settable. The set may have another
place or a constant for each, and for the header, the ARP control and interval, the MAC of the gateway, the backup gateway,
the community string and the VLAN's priority: see [`ipmi.lan`](../reference/roost.md#ipmi-1). The status lists the place of
each parameter that has one, and names those that are constant. Only what Redfish shows changes: the node still listens
where it did, and its sessions go on.

| Parameter | What it is |
|---|---|
| 0, set in progress | what the controller alone holds, 0 or 1 |
| 1 and 2, the authentication types | those of IPMI 1.5 that the family says it offers, alike for each level |
| 3, 4, 5, 6, 12, 20 | the address, its source, the MAC, the mask, the gateway, the VLAN |
| 7, 10, 11, 13, 14, 15, 16, 21 | the header, ARP control, the ARP interval, the gateway's MAC, the backup gateway and its MAC, the community string, the VLAN's priority |
| 22, 23, 24, the cipher suites | how many the family offers, their ids, and the highest level of each in that order, administrator for one without a limit, which holds no login. A client can [set](#set-the-levels-of-the-cipher-suites) these levels. A login is held to its level only where the family's `suiteLimits` says so |
| 26, the threshold of bad passwords | none, the code 80h, but where the family's `badPasswords` has it: the account service's lockout, its times rounded up to tens of seconds; zeros where it locks nothing, or where the family does not count IPMI's failures |

Any other parameter has the code 80h, and a Set of one that is not settable has 82h, in lockdown too. A place that shows a null,
or a value that the parameter has no data for, reads as zeros. Where there is no address either, the mask reads as
255.255.255.255 instead, unless the set states it as a constant.

A Set is the PATCH that says the same: the family's code for `state` refuses it in lockdown, the one for `busy` under
an update that locks the controller's writes, and the one for `field` refuses a value that the parameter or the PATCH
does not take. Each Set is in force at once, so a client that sets the address, the mask and the gateway one after
another shows each step on both surfaces. A place in an array, as the first of `IPv4Addresses`, is written by a PATCH
of the whole array with the rest of it as it is, so a member that a client's PATCH left out of its object is put in.
Where a client has taken the object itself away over Redfish, as by a PATCH of an empty array,
or the family shows no such resource for now, the Set has the code FFh. A pin is of Redfish alone: neither command sees one,
and a Set stores none of it. The source may be set to 1, `Static`, to 0, which is `Static` too and reads as 1, or to 2,
`DHCP`. While it reads as 2, a Set of the address, the mask or the gateway has the code for `state`, whatever it gives and
however long that is; a PATCH still changes them. A Set takes no mask with a gap in it, nor 0.0.0.0, with the code for `field`; a PATCH does. A VLAN
that is turned off keeps its id.

A Set of 1 to set in progress where it is 1 has the code 81h, and refuses no other Set. The commit, 2, is taken where it is
1, and does nothing, as each Set is in force already; elsewhere it is refused with the code for `field`. A restart of the
computer or of the controller, a crash, a move between bundles and a restore put it at 0.

##### Set the levels of the cipher suites

Parameter 24 is settable whatever the set says, as `ipmitool lan set 1 cipher_privs` does. A Set gives a level to each of 16
places, in the order in which parameter 23 lists the suites; that of a place without a suite is kept, and says nothing. A level
above 5 and a reserved byte that is not zero are refused with the code for `field`.

The levels are a setting of the controller, which Redfish does not show. They outlast a restart, a loss of AC, a crash, and a
snapshot and its restore. A factory default puts back those of the family, and so does a move to a bundle whose family offers
other suites, or the same in another order. Where the family's `suiteLimits` is true they hold each login from then on in place
of the family's limits: a suite at level 0 has none, and one whose family gives it no limit is held too. No open session changes.

### Read the sensors over IPMI

| Command | Level | What it does |
|---|---|---|
| Get SDR Repository Info | user | the number of the records. Nothing can add to them, so there is no free space, and no time of a change is told |
| Reserve SDR Repository | user | a reservation, which ends the one before it, whoever has that |
| Get SDR | user | a record or a part of it, and the id of the next. A part that does not start at the first byte needs the reservation that holds, C5h else; more than a message has room for is refused with CAh |
| Get Sensor Reading | user | the raw value, and the thresholds it is past or the states asserted |
| Get Sensor Thresholds, Get Sensor Hysteresis, Get Sensor Reading Factors | user | what the sensor's record says of them |

The records are those of the set's [`ipmi.sdr`](../reference/roost.md#sensor-data-records), and a set without any serves an
empty repository. Nothing over IPMI changes a record or a sensor.

A sensor reads what a Redfish sensor of the same source reads at that instant, so every act on the machine shows in both. Put one
past a threshold with `machine/hold`, and end that with `machine/release`:

```
curl -s -H "$AUTH" -d '{"signal": "card1.temp0", "value": "45"}' $O/machine/hold
```

The controller judges the thresholds at each second of the node's clock, and at each act, whether or not a client asks. A
threshold that was reached stays so until the reading is back past it by more than its hysteresis. What crossed a threshold
between two of these and came back is not seen, as it is in no Redfish reading either. A sensor of a part that is absent or
has no power has no valid reading, and answers in the family's form.

A restart of the controller, a crash and a restore end every reservation. The first two have the thresholds judged afresh; a
snapshot holds which of them were reached, and a restore puts that back.

### Read the FRU devices over IPMI

| Command | Level | What it does |
|---|---|---|
| Get FRU Inventory Area Info | user | the size of a device, which is read by bytes |
| Read FRU Data | user | a part of a device, after the number of its bytes. A read that asks for more than the family gives at once, or than is left, is cut to that; one that starts at the end or past it is refused with C9h |

The devices are those of the set's [`ipmi.fru`](../reference/roost.md#fru-inventory-devices). A device there is none of, and one
whose part is absent, answer with the family's code for `noDevice`, CBh by default. So does every device of a set without any.
Write FRU Data is not served (C1h): what a device tells changes as the machine does, and by nothing written over IPMI.

A device tells of a part what the controller has of it at that instant, as Redfish does, so a replaced part changes both at
once:

```
curl -s -H "$AUTH" -d '{"component": "card1", "serial": "SYN-CRD-0002"}' $O/machine/replace
```

A pin holds its place in Redfish alone: no IPMI command shows it.

Each read is of the device as it is then, as of a controller that reads the part's memory at every request. Parts read before
and after a replacement do not join to one device: they mix the old text and the new, and an area's checksum fails, so read the
device again. A controller that keeps a copy until it looks for its parts again would show the old part meanwhile; a `stale`
surface does that.

### Read the event log over IPMI

Where the set's [`ipmi.sel`](../reference/roost.md#the-system-event-log) names a log, these serve it. It is the log that
Redfish shows: a record that IPMI adds is in both, and so is an entry that a machine event or an act appends where its model
states an `event`; one without is in Redfish alone. A clear over either empties both.

| Command | Level | What it does |
|---|---|---|
| Get SEL Info | user | the number of records, a free space of `FFFFh`, which is that much or more however full the log is, when a record was last added and the log last cleared, and whether it has dropped an event since, as it was full and stops |
| Reserve SEL | user | a reservation, which ends the one before it. See below for what else ends it |
| Get SEL Entry | user | a record or a part of it, and the id of the next. A count of FFh gives the whole record, whatever the offset; with any other an offset of 16 or more, or a count over 16, has the code for `field`. No part needs a reservation, and one that is given must hold; C5h else. An empty log and an id that there is not have CBh |
| Add SEL Entry | operator | appends a record of type 02h under an id and a time of the log's own, not those of the request. One of any other type is dropped, and answered as if it were stored, with the id that it came with. A log that is full and stops has the family's code for `full` |
| Clear SEL | operator | clears the log at once, of all that is in it by then, with the reservation that holds. Its status, which needs that too, is always that of a clear that is done |
| Get SEL Time | user | the controller's clock, in seconds of UTC |
| Set SEL Time | operator | sets that clock. While NTP is on every time is refused with the code for `state`, and else FFFFFFFFh, which says no time, with that for `field` |

A family may have an add that stores nothing and reads of whole records alone, by `selAddsDropped` and `selReadsWhole` of its
[`ipmi`](../reference/roost.md#ipmi).

One reservation holds at a time, whichever session has it, and only commands of IPMI end it: an Add SEL Entry of a whole
record, also one that is dropped or refused, a Clear SEL that clears, and the next Reserve SEL. What a machine event, an act
or a ClearLog over Redfish does to the log leaves it, so a clear takes entries that came after the reservation too. It goes
with the IPMI sessions as they all end: at a reset or a crash of the controller, a loss of AC, a factory default, a restore, a
move to another level, a restart or a crash of the IPMI service, and as IPMI over LAN is turned off. A reservation holds no
record in the log: the parts of one read under it are of one record for as long as the log has that, and CBh says that it is
gone. Read them by the record's own id, as 0000h and FFFFh name whichever is the first and the last by then.

Get SEL Allocation Info, Partial Add SEL Entry, Delete SEL Entry and the two commands of the UTC offset are not served.

A clear passes what a ClearLog over Redfish does. Lockdown refuses it, an add and a set of the clock with the family's code
for `state`, and an update that locks the controller's writes with its code for `busy`. An add that stores nothing is refused
alike, but needs no room in the log. What the log's model states for `log-cleared` it appends after a clear over either
surface.

A record's id is that of its entry in Redfish, up to FFFEh; the entry after that has 1 again. An entry that no record could
hold takes room in the log, and IPMI passes over it, also in the time that a record was last added. IPMI gives the records
in the order of their ids, also where the capture lists the newest first; Redfish lists the entries so once the log has
changed. A record that a client added shows in Redfish as a `SEL` entry of the severity `OK`, by its sensor and event. The
event sent to subscribers for it names the message `ResourceEvent.1.0.ResourceCreated`.

The controller's clock refers to the machine's, which is the node's clock, plus an offset of its own that is zero until a
client sets the clock. Each controller of a node has one of its own. Redfish shows it at the place that the set's `clockAt`
names, in the captured time zone, and a PATCH of that place, where the set keeps it by `stored-settings`, sets it as Set SEL
Time does. A value there that is no date and time from 1970 to 2106 is refused as one of the wrong form. The resource's
`ETag` leaves the clock out: it holds as time goes by and when the clock is set, over either surface, and any other change
moves it. How far it is from the node's clock is kept over a restart, a factory default, a loss of AC, a crash, a snapshot
and a move to a level that serves the log, but where NTP is then on. A `DateTime` that a client had stored at a level where
the clock is not shown is dropped by a move to one where it is, and by a restore there.

While the controller's NTP is on, its clock is the node's, as a synchronised one shows the true time, and no client sets it.
Set SEL Time has the code for `state`, and a PATCH of the place that `clockAt` names is refused whole with status 400 and
the message `PropertyValueConflict`, which names the clock and the NTP property. The set's `ntpAt` names the place that says whether NTP is on, as `NTP/ProtocolEnabled` of the manager's
`ManagerNetworkProtocol`; where the set names none, NTP is off. So against a capture whose NTP is on,
`ipmitool sel time set` fails until a client turns NTP off by a PATCH there:

```
curl -sk -u admin:example-password-1 -X PATCH -H 'Content-Type: application/json' \
  -d '{"NTP": {"ProtocolEnabled": false}}' $R/redfish/v1/Managers/1/NetworkProtocol
```

A PATCH of `{"NTP": {}}` [asks for nothing](#writes-of-objects-and-arrays), and NTP stays as it is. Where the place is in an
array and a PATCH of that array leaves the member out, NTP is on or off as the capture has it.

Wherever NTP comes to be on, how far a client had set the clock from the node's is gone: as a client turns it on, over a
factory default or a restore that has it on, and at a move to a level that does. What the logs have dated stays so, and later
entries are dated by the node's clock. Turning it off moves nothing: the clock goes on from there until a client sets it. NTP
servers that do not answer are not modelled. A pin of the place is of Redfish's view alone, and changes neither.

Every time that a controller shows is of its clock: the `Date` header, Get SEL Time, the place that `clockAt` names, the dates
of log entries and the events that tell of them, the `StartTime` and `EndTime` of a Task, the timestamps of metric reports, and
the `LastStateTime` of a boot's progress. What is dated already keeps its date, so a Task under way as the clock is set back may
end before it started. The `DateTime` of a LogService runs with the clock, in its captured time zone, where the controller grows
the log, unless the set has a client write it by `stored-settings`; the resource's `ETag` leaves it out. Any other `DateTime` is
served as captured. An answer that the BMC relays has the BMC's `Date`, and in its body the times of the controller that it
comes from, as a resource of that controller has where the BMC answers with it expanded.

What a controller measures goes by the node's clock, which a client does not set: boots, timeouts, lockouts, sessions, a
report's refreshes and sensors. So a set of the clock ends no session and fires nothing. The operator API and the request log
tell the node's time too.

### Use the console over IPMI

Where the set has [`ipmi.sol`](../reference/roost.md#serial-over-lan), a client reads and types at the serial console of the
computer by serial over LAN, as `ipmitool -I lanplus sol activate` does. The activation names the port that the node is bound
to, and ipmitool compares that with the one it dialled. So where a port mapping stands before the node, publish the port under
the number that the node is bound to; `--ipmi-addr` sets that. You are the host:

```
curl -s -H "$AUTH" -d '{"computer": "host", "text": "login: "}' $O/machine/console-write
curl -s -H "$AUTH" -d '{"computer": "host"}' $O/machine/console
```

| Command | Level | What it does |
|---|---|---|
| Activate Payload | the one set, `user` by default | gives the session the console, at the port of IPMI over LAN. 80h while it is active, in the same session too; 81h where it, the user's access to it or the channel is disabled; 84h where the request does without the encryption that the session has |
| Deactivate Payload | user | ends it, with 80h where none is active. That of another session takes a login of the same user, or the level of an administrator |
| Get Payload Activation Status, Get Payload Instance Info | user | whether it is active, and in which session |
| Get Channel Payload Support, Get Channel Payload Version | user | what the channel carries |
| Get User Payload Access | operator | whether a user may activate it, as each may by default |
| Set User Payload Access | administrator | sets that. It holds from the next activation on |
| Get SOL Configuration Parameters | user | the parameters 0 to 8, but for the bit rates where the set states none |
| Set SOL Configuration Parameters | administrator | sets the parameters 0 to 4. The intervals, the threshold and the retries hold for a console that is active too, the others from the next activation on |

One session has the console at a time, and it starts with what the host writes from then on: what was written before is not
shown. Each packet of output goes again until the console acknowledges it or the retries are spent, when its characters are
lost and the stream goes on. A console that answers with a NACK holds the output up until it acknowledges. Output
that the 64 KiB bound took before it was sent is lost too, and the next packet has its overrun bit set. The status counts both
as `solCharactersLost`.

That count leaves out what no console was owed: what the host wrote while none was active, what a console flushed, and what
was unsent or not acknowledged as the console ended. Characters that a console took of a packet that was given up later are
in it, since the packet goes and is lost as a whole. Nor does it tell of what was typed. The answer does where the host did
not take it, but not where the host does not run: that is acknowledged, and lost without a word.

A retry interval of 0 has a packet's copies sent back to back, as IPMI says: with the 7 retries of the default, 8 copies
at once. The packet is lost where no acknowledgement comes within 10 ms of the last. A client far away needs an interval.

A packet that is typed is taken whole, or not at all where the host has no room for all of it until it reads: the answer is
then a NACK of no characters, and the same packet may come again. What is typed while the host does not run, as it is off or a
reset holds it, is acknowledged whole and lost. A packet that was acknowledged and comes again is answered as before, and
is typed once; one that was refused is judged again, as the host may have room by then. A break, and each other signal of the
serial port, is acknowledged and does nothing: the host here has no port that would see one.

| What happens | The console |
|---|---|
| the host stops running or runs again, at a power-off, a power-on or a reset that takes time | stays, is told nothing, and shows what the host writes next |
| another session deactivates it or closes its session | ends without a word |
| its own session does that | ends with the answer to the command |
| the channel takes no messages any more | stays, as its session does: the setting is for the logins and the activations after it |
| its session times out, its account goes, the controller resets or is restored, the IPMI service restarts or crashes, IPMI over LAN is turned off | ends without a word |
| the IPMI service is stuck | is sent nothing, and takes nothing typed |

A family with [`solNotices`](../reference/roost.md#ipmi) tells the console more. A packet with the NACK and the
"character transfer unavailable" bits says that the host stopped running, and one with the NACK bit alone that it runs again.
What is typed between is refused with both bits. A command of another session's that ends it sends one with the NACK and the
"SOL deactivating" bits. Nothing is sent where its own command ends it, since a client may take the first packet that comes for
the answer.

What a client sends keeps its session open, an acknowledgement too. Output that nobody acknowledges does not, so a client that
vanished loses the session at its timeout. A packet is no request: `ipmi-requests` lists none and no fault meets one, while
the commands above are requests as any other.

The settings and each user's access outlast a reset of the controller, and the snapshot holds them. A factory default puts the
set's back. The settings belong to a bundle whose set has `ipmi.sol`: a move to one without it drops what a client set, so that
a move back finds the set's own, and a restore there of a snapshot that holds some is refused. A user's access belongs to the
account, and goes with it through both.

### Use a vendor's commands over IPMI

tyto has no OEM or group-extension command of its own. A family states those of its controllers in its
[`ipmi.oem`](../reference/roost.md#oem-commands), and the status lists each in the row `IPMI OEM commands`: its function and
number, whose it is, the level it needs, and what it shows, sets or does, with `constant` for one that answers the same
always. Any other is answered with the family's code for `unserved`, C1h by default, and so are the commands that give out
credentials for Redfish, whatever a family states. An answer under function 2Ch or 2Eh begins with the group that the request
names, also where a fault sets its code, and a request too short to name one has the code for `length`, C7h by default.

Such a command shows what the controller has of the machine and of its own settings, as Redfish does, and does only what
Redfish could:

| A command that | Is |
|---|---|
| acts on the host | the reset that a chassis control would do. A lockdown lets it by. The family may have it refused while the host is on, or off, with a code of its own |
| sets something | the PATCH that says the same. It is refused with the code for `state` in lockdown, which lets by only the indicator that identifies the machine, or once the object that held the property is gone, and with the one for `field` where the value is none that the property may have |

Both are refused with the code for `busy` while an update locks such writes. On a `stale` surface each command shows what it
showed as the surface went stale, and what it sets or does reaches the controller. A fault finds the command by `netFn` and
`command`, which are all that it and `ipmi-requests` know of it: commands of two groups with one number are one to a fault.

### Controller load

A controller whose set has the `load` capability climbs a ladder as its load rises: slower answers, then refusals in the
family's error form at 503, or at 429 with `Retry-After`, then connections taken and left silent, then its last state.
Each step is reached once its threshold holds and the one below it is reached, one step for each request answered or
connection taken; it steps back down by itself as its load falls or its `for` ends, on the node clock, and a step it
lands on times its `for` from then. Only the connections of the service's process up now count. A slow service waits
out its delay before the controller is asked, so that the answer is made, and dated, once the delay is over; a request
whose delay ends after the service went silent or stuck is held as one read then would be, and not answered. A refusal
counts as an answer and is logged as one; a controller booting meanwhile answers as it does while booting. A silent
service notices, on Linux only, a client it holds that leaves, and the connection stops counting; elsewhere give a silent
step reached by `connections` a `for`. The last state is drawn
from the seed of the node's life, so a restart after a panic or a move to another level draws afresh: self-recovery,
where the service restarts at once, the request that reached it dropped, its connections reset and its sessions ended, and
the controller restarts with it and answers once it has booted; or stuck, where its Redfish service answers
nothing until an act the ladder names ends it: a manager reset through the service, while the service still answers, a
reset of the controller, or an AC cycle. Any reset of the controller before the restart is made stands for it, and a `surface-set` before it cancels it. A stuck
state scoped to the surface also ends with a reset of the controller, while one scoped to the controller does not. A
relayed controller with a ladder counts the requests relayed to it. While it is slow, a request the BMC relays to it
waits out its delay before the BMC takes anything for it, and then meets the BMC's service as one just read; a request
the BMC answers itself, one it refuses for its credentials among them, waits nothing of it. In any other state its load
reached, the BMC answers for it in its not-ready form. Start the node with `--seed` to repeat
the draws. `status` lists each controller with a ladder among the `surfaces`, its state and `"by": "load"` while its
load holds it. `surface-set` replaces the state its load reached; a relayed controller takes none. A `connections`
threshold at or past the family's connection cap is refused as a limit the tree cannot reach.

### Firmware updates

A controller whose set has the `firmware-update` capability takes an image pushed to the update service's
`HttpPushUri` as the body, or to its `MultipartHttpPushUri` as the `UpdateFile` part of a form. It answers 202 with a
`Location` for the task it made, and the task is read at that path. The image is hashed as it streams and kept nowhere,
so a client may push far more than memory holds; one over the set's `maxImage` is refused unread, and the connection
closes. An upload must declare its length: a chunked one, or one with no `Content-Length`, is answered 411 unread and the
connection closes, and one of no bytes is refused as malformed. A form's `UpdateParameters` may hold members tyto does not
read, such as `ForceUpdate` or `Oem`; `Targets` and `@Redfish.OperationApplyTime` are held to their types, and where
the set states `targets`, an update writes only the firmware its `Targets` name
([capabilities.md](../reference/capabilities.md#firmware-update)). What the
digest names is the operator's expectation, if one states it, else the tree's `images.yaml`: the
versions the image sets land in the pending slots of the parts the controller flashes, to be realised by the resets the
hardware states, or the image is refused in the form the set names. Where any digest is stated, an image none names is
refused; where none is, it is taken and sets no version, and `status` counts it as unmapped. A run's `sets` are the
slots it wrote, as `<component>.<firmware>`. The counts in `status` are of every update the node has run, those that
`updates` no longer lists included.

A set that also states `fetch` takes a `SimpleUpdate` too. Its `ImageURI` is fetched over the protocols `fetch` lists,
among `HTTP` and `HTTPS`, and the fetch is done before the answer, so the image is judged as a pushed one is and the 202
comes after it. A `TransferProtocol` it does not list is refused as a value not in its list; an address it cannot read,
one with no scheme or whose scheme is not the protocol's included, as one of the wrong form, which repeats the address
without any login it holds; and a body that is not an object of the right types as malformed, all before anything is
fetched. A protocol left out is the address's scheme. The fetch checks no certificate, takes no proxy from the environment
and sends none of the request's credentials. It follows at most three redirects, to a protocol listed, under `maxImage`
and the set's `limit` (at most 30 minutes, 2 by default). A fetch that fails for any reason, a 404, an image over
`maxImage`, one cut short, one framed only by the connection's close, or no image at all included, ends in the set's
`fetchFailed` form, or in a task that ends in `Update.1.0.TransferFailed`, and says nothing of why. The run is listed as
a `simple-update`. While it fetches the controller is busy, as it is while it reads a pushed image, and goes on answering
its other requests; a controller reset, a level move or the client going abandons the fetch at once and waits for
nothing, and no slot is written.

```
$ curl -s -H "$AUTH" -d '{"sha256": "<64 hex>", "refuse": "bad-image"}' $O/update/expect
{"id":1}
```

Expecting a digest already expected, or more than 64, is a 409, as is any expectation or clear on a node whose
controllers take no updates; an expectation of a refusal no set states is a 400. A second image pushed while one is read
is refused as the set's `busy` form. The tasks are lost with the controller's reset, and a level move abandons an image
still being read; the runs `updates` lists are the node's, and stay, and no task id is given twice.

An update can be refused by an act too, as a BMC refuses one for a reason tyto does not model. `update-refuse` arms one of
the forms the set states under `refusals`, which answers as the roost says it does: an immediate answer, or a task that
ends in an exception holding its messages, and in either case with no slot written and no flash started. An armed refusal
meets updates in the order they were armed, and the first that applies to one refuses it. It applies to the next `count`
updates, one where none is given, from `window.after` for `window.for` on the node clock, counted from when it was armed;
it may name the `controller` the update is of, and a `component` the image sets a slot of, and an update of any other is
taken. A controller whose set does not state the form is not refused by it. It meets an update once its image is read, so
it comes before what the digest names: the run says `"by": "act"` for it and `"by": "image"` for a refusal the digest's own
form gave. Where the tree has a `firmware-steps.yaml`, an update whose result it does not allow, judged last, is refused
in the form its `refusal` names, and the run says `"by": "steps"`. An update that was busy, too large or malformed, or
whose fetch failed, is refused as before and uses none of
the count. An act may be scheduled, so `{"after": "10m", "act": "update-refuse", "body": {"form": "bad-image"}}` is a
refusal at ten minutes.

```
$ curl -s -H "$AUTH" -d '{"form": "bad-image", "count": 2, "component": "bmc"}' $O/update/refuse
{"id":1}
```

`updates` lists what is armed, with `applied` for how often each has refused. A run refused before its image was judged
(busy, too large, malformed, a failed fetch), or by the machine, says no `by`. An entry whose count is spent or whose
window has shut holds its slot until it is cleared. At most 64 are held, and one more is a 409, as is any arming on a node
whose controllers take no updates, or naming a controller that takes none. A form no controller states, a controller the
node lacks, a component no controller the refusal applies to flashes, and a count or window out of range are 400. The
refusals are the node's: they stay across a controller's reset and a level move, and are not in a snapshot, as a protocol
fault is not. At a level whose set does not state the form an entry refuses nothing and keeps its count.

A set that states `phases` under `firmware-update` runs an update that sets versions in phases on the node clock, and so
takes time. The 202 comes at the start of the verify, with a running task that shows the `transfer` and `verify`
messages. After the verify's `for` the images are flashed, in one act of the machine that takes them all or none: each
firmware is flashed for its rule's `applyFor`, or the apply phase's `for`, counted from the verify's end however the
clock is advanced. When the flash ends the image waits pending, the run is in `activate`, and the controller is free;
the reset that realises it completes the run. Until the verify and the apply end the controller is busy, and a second
update is refused as its `busy` form. A controller reset or a level move during the verify abandons the update; a client
that goes once it has the 202 abandons nothing. Once it is applying the update is the machine's, and runs on through a
level move. What takes a part's power ends its flash: a cut of AC, or a power-off or DC cycle that the chart carries to
the part. So does the controller that flashes it going away, by its own reset or with the unit's AC: a controller is on
standby power, and a chart that carries a power-off, standby or DC cycle to a part holding a controller's own image is
refused. A warm reset takes no part's power, and an OS that restarts or shuts down its host takes only what the chart
carries the power-off to, so a BMC's flash runs on through both. An ended flash leaves what the firmware's `interrupted`
rule says: the run is `interrupted` and holds the first `outcome`, the task ends in an exception, and `status` counts
it. A part left `dark` answers nothing, and a controller whose own image it holds is down, through a return of AC and a
restore of a snapshot, until `replace` brings the part back; `reseat` does not. A part a rule may leave `dark` must have
its serial bound, or the node refuses the roost. A part left on `fallback` keeps its version and shows a mark a binding
may read. Without `phases` an update completes at once, as it did.

In such a set a refusal by a task, armed or the image's own, runs as a taken update would until its phase: the 202 holds a
running task with the `transfer` and `verify` messages, the controller is busy, and its `lock` holds. The task ends in the
exception as the verify ends for a refusal in `verify`, or in `apply`, which it never begins; one in `activate` shows the
apply's messages from there and ends after the apply's time. Nothing is flashed. A refusal in `transfer` ends at once,
after the `transfer` messages, as every refusal does in a set without `phases`.

`update-stall` holds an update that sets versions in a set with `phases` in the phase it names, as a BMC whose update hangs
does, for no cause tyto models. It applies to updates as `update-refuse` does, by `controller`, `component`, `count` and
`window`, which choose the updates it holds when they are taken into their phases. Its count is spent only by an update
that reaches the phase: one refused, one that sets nothing, or one that ends before the phase takes none of it. A window
chooses and does not bound: an update a stall holds stays held once the window shuts, until it is cleared. The update
runs until it reaches the phase and then stays there however far the clock goes: its task is `Running`
at the phase's percent (0 in `transfer`, 25 in `verify`, 50 in `apply`, 75 in `activate`) with no end time, its run says
`"stalled": true`, and the controller is busy, its `lock` holding as the phase's would. Nothing of the stalled phase
reaches the machine: a stall in `apply` shows the apply's messages and flashes nothing. A stall in `activate` holds the
run there even once a reset realises its images. Clearing the stall, with `update-stall-clear`, lets the update go on: the
stalled phase runs whole from the clear. A controller reset or a level move abandons an update stalled in `transfer`,
`verify` or `apply`, and ends a stall in `activate`, whose update then goes on as it would; so does a crash, whose
controllers start again as after their reset. A node none of whose
controllers runs its updates in phases answers 409 to a stall and its clear; `updates` lists what is armed under
`stalls`.

### Attestation

A controller whose set has the `attestation` capability measures the parts it names from the machine. A part's
measurements are those of its integrity resource as captured while its serial and the active versions of its firmware
are those the node started with, whatever bundle a `level` move or a self-levelling puts the node at since. Once either
moves, each measurement is drawn from the part's serial, its versions and the measurement's index, at the captured
length of its hash, and the summary hashes the measurement blocks in it in index order, as SPDM 1.2 does. So a flash
that is realised, or a `replace`, changes what a client reads, and a flash that is only pending does not.

Served with `--test-ca`, and a `--deployment-id` to draw its root from, the node re-signs those parts under a test
certificate authority. A part's certificate is its own under the root, drawn from the node, the part and its serial, and
its certificate resource describes that chain: its type, issuer, subject, validity, serial and fingerprint. Its
`SPDMGetSignedMeasurements` action answers an SPDM 1.2 exchange whose last response holds the measurements asked, all
of them in index order where none or 255 is named, and is signed by the part's key. A client that trusts the root from
`attestation/root` verifies the chain and the signature. Every node of a deployment holds the same root and its own
device keys. The keys are drawn in memory and never written, and anyone who knows the deployment's id can draw them:
the root is for tests only. A part captured with no certificate does not support the action.

With `--test-ca` the node refuses to start where a part's capture is not one it can sign: measurements of one SHA-2
hash, each a digest of its own index from 1 to 254 and of a type SPDM 1.2 holds as a digest, and a certificate in a
slot from 0 to 7. The refusal names the reason. A node that attests no part refuses `--test-ca`. Without it the
certificates are served as captured, the action is not supported, and a part the CA could not sign is served as
captured too.

```
$ curl -s -H "$AUTH" $O/attestation/root
{"root":"-----BEGIN CERTIFICATE-----\n..."}
```

`attestation-arm` arms a symptom on a part. `mismatch` moves its measurements while they stay validly signed, so a
client finds them authentic and unlike its reference. `missing-certificate` empties the certificate and drops it from
the action's answer. `recovery` measures the part as if it ran the recovery image its firmware rule names. Each shows
the values the set states under `shows` while it stands; where two symptoms show at one place the later of the three
wins. A symptom stands until it is cleared, until the part is replaced, or until a `restore`, which drops every
symptom as it drops pins. Symptoms are the node's: they stay across a controller's reset and a level move, and are not
in a snapshot. A part no set names, or a symptom of
another word, is a 400.

### Event logs and events

A controller whose set has the `event-log` capability appends to its logs as the machine's events happen, by the model
the set states ([capabilities.md](../reference/capabilities.md#event-log)), and `controller-log` appends an entry by its
name. With `event-service`, each entry appended is also an event: pushed to each destination a client subscribed, and
written to each client of the service's server-sent event stream. A controller that is down, booting, without AC or
crashed, logs and sends nothing, and what the machine does meanwhile is lost to it. A snapshot holds the logs; a restore
puts them back, drops the subscriptions clients made and ends every stream. A controller reset and a move to another
level end the streams too; a move carries the subscriptions clients made, and the events waiting for each, to the new level,
which lists them beside those of its own capture, less any a client deleted.
[bounds.md](../bounds.md#event-logs-and-the-event-service) gives the limits.

### Writes of objects and arrays

On a modelled node a PATCH of an object is one of its members, at any depth: each is judged and kept as if it were sent
alone, and those it leaves out stay as they are. An object without a member, `{}`, asks for nothing. A PATCH that names a
property and comes down to nothing, as `{"NTP": {}}`, is answered as done and changes nothing, an account's too. A body of
`{}`, or of annotations alone, has the family's `malformed` form.

`{}` is judged against what was captured at its place, whatever a client has written there since. Over a string, a number, a
boolean or an array it is refused as a value of the wrong type. Over a null, or at a property that the resource does not show,
it is refused as one that may not be written, unless it may: then it asks for nothing too, but where the property is the
machine's and has values of its own, which `{}` is none of.

Two limits, where Redfish has more:

- An array is taken whole, with the objects in it. Redfish has an element `{}` leave the one at its place as it is, null take
  it away, and an object given in part merge into it; here each is stored as given.
- A resource that [`stored-settings`](../reference/capabilities.md#stored-settings) keeps whole takes no write of a member
  within its objects: that has the family's `notWritable` form, unless `pointers` names the member.

A snapshot of an earlier version may hold an object that a client gave as `{}`, which then hid each of its members.
A restore takes it for nothing, so the members show again, as captured or as a client last wrote them.

### Accounts and sessions

On a modelled node a client may write the account policy and the session timeout, where the captured resource shows the
value and takes a PATCH: the account service's `MinPasswordLength`, `MaxPasswordLength`, `AccountLockoutThreshold`,
`AccountLockoutDuration` and `AccountLockoutCounterResetAfter`, and the session service's `SessionTimeout`. Sessions and
accounts follow the written values from then on. A reset and a restore keep them, and a factory default returns to the
captured ones. Where the family's privilege map says nothing of the two services, a write needs `ConfigureUsers` on the
account service and `ConfigureManager` on the session service. The timeout `controller-session-timeout` sets wins over
any a client wrote.

## Errors

A refusal is a bare status: no body and no content type, so it never repeats what you sent. The API judges a call in this
order, and each step reads nothing the one before refused:

- **401**: The call does not bear the token. The answer carries `WWW-Authenticate: Bearer`. Nothing else is checked first.
- **404**: The path is not one of the API's, or the node does not hold the route (a machine act or `level` on a replay).
- **405**: The method is not one the path takes; the answer carries `Allow`.
- **413**: The body is longer than the route reads: 4 KiB for an act.
- **400**: The request is refused: the body is not strict JSON of the act's shape (a name twice, an unknown or missing
  member, an empty string, `null`), a value is refused (`25h` to `clock/advance`), or the machine does not know the name.
- **409**: The node's state refuses a sound request: the hardware would not carry the act out, the target is outside the
  machine's wiring, the pin table is full, 256 schedule entries are pending, the bundle `level` names cannot hold the
  node's state, or the tree's firmware steps do not let it follow the bundle the node is at.
- **500**: The node could not answer.

A call that is refused changes nothing. A scenario's operator step may expect one of these by `expect: {status: 409}`; see
[scenarios.md](scenarios.md).

## Where to go next

- [operator-api.json](../reference/operator-api.json) holds every member of every body, and every status of every call.
- [serve.md](serve.md) says how to start the node and read its validity.
- [test-a-tool.md](test-a-tool.md) puts the acts, faults and pins to use in a test of a tool.
- [scenarios.md](scenarios.md) drives these acts from a scenario, so a run is repeatable.
