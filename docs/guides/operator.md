# Drive a node with the operator API

The operator API is how a test or a person changes a served node while the tool under test talks to it: step its clock,
press a machine's power button, inject a fault, pin a value, save its state and put it back. This guide lists what you
can ask, shows three worked calls, and says how the API refuses. Start a node first, as [serve.md](serve.md) describes.

The complete description, with every body's members and every status, is the OpenAPI document
[operator-api.json](../reference/operator-api.json). A modelled node serves the same document at
`/admin/v1/openapi.json`, to a call that bears a token.

A program in Go can use the package `github.com/sineferro/tyto/nodeapi`, which is a client of this API. It has what a program that
runs many nodes needs: status, the clocks, the machine's state and its changes, which `ChangesWait` can
[wait for](#wait-for-a-change), the schedule, snapshots, and any act by its name.
Its package `nodeapi/fake` is a node in memory for that program's tests. The records of `--inventory` are in the package
`github.com/sineferro/tyto/inventory`.

## The calls

The API lives under `/admin/v1/` on the operator listener, which answers on `127.0.0.1:9443` unless `--admin-addr` says
otherwise, over plain HTTP unless the node was given [a certificate](serve.md#serve-the-operator-api-over-tls) for it.
Every call bears a token, the admin's here, which [a file may change](serve.md#files-that-change-while-the-node-runs) while
it runs:

```
export TYTO_ADMIN_TOKEN=...        # the value the node was started with, or the one it printed as "token <value>"
O=http://127.0.0.1:9443/admin/v1
AUTH="Authorization: Bearer $TYTO_ADMIN_TOKEN"
```

A call with [a token that may only read](#a-token-that-may-only-read) can make the reads alone.

Reads are `GET` and take no body:

| Path | Answers |
|---|---|
| `status` | the run's validity block, as [serve.md](serve.md#read-the-runs-validity) describes; the `seed` the node draws from, in hex, a drawn one included; on a node started with `--roost`, the roost's content digest as `roostDigest`, and its `--roost-revision` label as `roostRevision` when one was given, and `captures`, each sanitized capture of the roost the node has served, by `name` and `digest`, in the order first served; on a node with a controller that can desync, or a dark one that holds desync, a `desync` block too; a `surfaces` block, the state of each surface that has a life of its own, on a node that has one; an `updates` block of the counts of updates under way, refused, or taken with no version set, when any is not nought |
| `updates` | the firmware updates: the images expected, the refusals armed, the runs the node kept (the last 64, and how many older were dropped) with their state, phase and task, and no image or client byte |
| `requests` | the requests the node answered, over every surface, in the order they came: method, path, query, authentication, status, times, and any fault or pin; one that came over IPMI has its times and an `ipmi` member, which holds what `ipmi-requests` lists, and the others empty |
| `redfish-requests` | those of them that came over Redfish alone |
| `ipmi-requests` | those that came over IPMI alone, on a node whose platform serves it at any of its bundles: times, channel, session, level, network function, command, completion code, the length of its data, never the data, and any fault; the time of a request that an `ipmi-latency` fault delayed is the end of its wait, not when it came, or when it was dropped; a request that a fault left neither carried out nor answered has no code; a login and a ping are no requests |
| `clock` | `{"now": ..., "scale": 1}` |
| `machine/power` | each computer of the machine, by name, and its power as `machine` shows its `<computer>.power`: `[{"computer": "host", "power": "powering-on"}]`, one of `on`, `off`, `powering-on` and `powering-off` (a modelled node only) |
| `machine` | the state of the machine, by key: `{"now", "life", "seq", "structureDigest", "presentationDigest", "state": [{"key": "host.power", "value": "on"}, ...]}` ([below](#follow-the-machine); a modelled node only) |
| `machine/changes?after=7` | what changed in it after an event, whole instants of at most 4096 changes together, which it can [wait for](#wait-for-a-change) (the same) |
| `machine/identity` | the numbers of the hardware that can be changed, those of its parts and those that a Redfish resource shows and no part has ([below](#change-the-numbers-of-the-hardware); a modelled node only) |
| `machine/structure` | what the machine is made of, with its state at the same instant ([below](#read-the-structure-of-the-machine); a modelled node only) |
| `machine/presentation` | how it is shown: the PCI functions a computer's operating system finds, and the places of Redfish and the sensors of IPMI that show each key; and the numbers of its hardware beside [those that it started with](#what-is-not-as-it-was-at-first) (the same) |
| `alarms`, `alarms/gpu-hot` | the alarms of the machine, or one of them: what it waits for and does, whether it is on, and for each part whether it stands ([below](#set-an-alarm); a modelled node only) |
| `controller/clocks` | what each simulated controller's own clock shows: `[{"controller": "bmc", "now": ...}]`, or `[{"controller": "bmc", "reason": "absent"}]` for any controller, an emulated one too, that is [out](#replace-the-bmc); the node's is `clock` (a modelled node only) |
| `protocol/faults` | the faults in force |
| `schedule` | the node's schedule: `{"now", "entries": [...], "dropped"}` (below) |
| `attestation/root` | `{"root": "<PEM>"}`, the test CA's root certificate (a node served with `--test-ca` only) |
| `snapshot` | the machine's and each controller's durable state, and what any controller holds out of step, as JSON (a modelled node only) |
| `snapshot/taken?name=site-7` | the snapshot that the act `snapshot-take` kept under that name ([below](#take-a-snapshot-at-an-instant); a modelled node only) |

Questions about the machine in GraphQL go to `POST graphql` ([below](#ask-in-graphql); a modelled node only).

On a node whose BMC runs from its firmware image, the three request logs are refused with `bmc-emulated-simulated`: the
node reads none of the firmware's requests. `snapshot` is refused with it too, and `machine/power`, which reads the
machine and not the controller, is how to see whether a computer has power.

Writes are `POST` with a JSON body, but `controller/session-timeout`, which is `PUT`, and `machine/identity`, which is
`PATCH`. Each is an **act**, named by its
operation id: the path below `/admin/v1/` with `/` written as `-`. A scenario names an act by that id; see
[scenarios.md](scenarios.md). The success status is 204 with no body, except where the table says 200 and the answer is
a JSON object.

| Act | Body | Answers | On |
|---|---|---|---|
| `clock-advance` | `{"by": "90s"}`, a duration of at most 24 hours | 200, the clock | any node but one that [runs a host in a virtual machine](serve.md#run-the-host-in-a-virtual-machine), which answers 409 |
| `clock-scale` | `{"scale": 2}`, from 0.001 to 1000, or 0 to pause | 200, the clock | the same |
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
| `controller-reset` | `{"controller": "bmc"}` | 204 | modelled, a controller that is in (409 for one [out](#replace-the-bmc)) |
| `controller-factory-default` | `{"controller": "bmc"}` | 204 | modelled, a controller that is in (409 for one [out](#replace-the-bmc)) |
| `controller-lockdown` | `{"controller": "bmc"}` | 204 | modelled |
| `controller-unlock` | `{"controller": "bmc"}` | 204 | modelled |
| `controller-reports` | `{"controller": "satellite", "refresh": "stopped"}`; `"running"` resumes | 204 | modelled, a controller that holds metric report entries (409 for one that holds none) |
| `controller-log` | `{"controller": "bmc", "log": "sel", "entry": "note"}`: appends the entry its `event-log` model names, with no cause | 204 | modelled, a controller that has `event-log` (400 for a log or an entry its model does not state, 409 where the log appends nothing: it is full and stops, or its controller is down) |
| `controller-apply-fails` | `{"controller": "bmc", "message": "<id>"}`: the next POST with settings staged applies none, leaving them kept or emptied, and the current settings show the message until an apply succeeds; a `machine-host-clear` of `settings-apply-fails` disarms it | 204 | modelled, a controller whose `staged-settings` states an `applyFailure` with that message (400 otherwise) |
| `machine-button` | `{"computer": "host"}`: turns a computer that is off on; on one that runs, asks its OS to shut down | 204 | modelled |
| `machine-button-hold` | `{"computer": "host"}`: turns a computer that is off on; one that runs, off at once | 204 | modelled |
| `machine-reset-button` | `{"computer": "host"}`: resets a computer that runs, as its reset button does; nothing happens to one that is changing its power, or to one that is off unless its hardware says that a reset turns it on | 204 | modelled |
| `machine-nmi-button` | `{"computer": "host"}`: sends the computer an NMI, as its NMI button does | 204 | modelled |
| `machine-ac-cycle` | `{"computer": "host"}`: takes the machine's AC and returns it; the computer starts again if it was on, and [any other one goes down](#lose-the-ac) | 204 | modelled |
| `machine-ac-loss` | `{"feed": "feed-a"}` | 204 | modelled |
| `machine-ac-restore` | `{"feed": "feed-a"}` | 204 | modelled |
| `machine-reseat` | `{"component": ...}`: with what it carries; a [BMC](#replace-the-bmc) boots again. The devices of all of a guest's [slots that name it](serve.md#slots-with-one-part) go out together and come in together | 204 | modelled |
| `machine-replace` | `{"component": ..., "serial": ..., "identity": {"mac.P1": ...}}`: a new part, seated well, with no fault of the old one's nor an image that waited in it; `serial` and [`identity`](#a-new-part-has-its-own-numbers) may be left out, and are then drawn. For a [BMC](#replace-the-bmc) or another controller `resources` can have its numbers. The devices of all of a guest's [slots that name it](serve.md#slots-with-one-part) go out together, and those of the new one come in together | 204 | modelled, a controller, or a part of any kind whose serial number a row of the roost binds, one of a controller's `stated` rows with the source `q:<component>.serial` (400 for another, as the new serial number would show nowhere: `invalid`, or `bad-body` where none is given) |
| `machine-identity` | `{"parts": {"nic1": {"mac.P1": ...}}, "resources": {"/redfish/v1/...": {"mac": ...}}}`, either or both, by `PATCH`: [other numbers](#change-the-numbers-of-the-hardware) for the hardware that is in | 200, the numbers of what was named | modelled, a part or a resource that has such a number (400, `invalid`, for another), and no number of an emulated controller's own that its board has no place for (409) |
| `machine-baseline` | `{}`, or `{"again": true}`: the numbers that the hardware has now are [those that it started with](#set-the-numbers-up-before-the-first-boot) | 204 | modelled, before the first boot (409 after it without `again`) |
| `machine-firmware` | `{"component", "firmware", "slot", "version"}`: writes the slot, of a part that is out too; a `pending` image takes the place of one being flashed | 204 | modelled |
| `machine-choose` | `{"component", "choice", "slot", "value"}`: sets a [choice][roost: roost.md#hardwareyaml] of a part, one that is out too: `pending` stages the value for the resets that realise it, from the first of them, or drops what is staged where it is the active one; `active` sets it at once, which a computer that runs meets at its next start | 204 | modelled, a part the hardware file gives choices (400 for another) |
| `machine-install` | `{"computer": "host", "images": [{"component": "disk", "firmware": "os", "version": "3.0"}, ...]}`: an [image that installs the computer](#install-an-image-on-a-computer) has arrived, and sets these versions | 204 | modelled, a computer the hardware file gives [`install`][roost: roost.md#hardwareyaml], with firmware that its controller flashes, one at least of the part that `install` names, none twice (400 otherwise); 409 while the computer is changing its power or in a reset (`transition`), while an image is being installed (`install`), where a rule of its hardware keeps it from the reset or the start (`conflict`), with no AC (`ac-off`), and for a part that is `absent`, `dark` or being flashed (`applying`) |
| `machine-hold` | `{"signal": ..., "value": "36.25"}`: a plain number, or for a signal the hardware file fixes in exponent form one such as `"2.5e-9"` too | 204 | modelled |
| `machine-input` | `{"signal": ..., "value": "3100.5"}`: the value a signal with `input` takes from outside the machine, a plain number. Without `value` it takes back the one that was given, and nothing where none was: the signal reads its `from` again, and [a flow](#a-machine-that-heats-itself) is the machine's own | 204 | modelled, a signal the hardware file gives `input` (400 for another) |
| `machine-inputs` | `{"inputs": [{"signal": "chassis.inlet", "value": "27.5"}, {"signal": "chassis.airflow"}, ...]}`: what `machine-input` does, to at most 256 signals at one instant, so that no step sees half of it; one that is refused leaves them all as they were | 204 | modelled, inputs, none named twice (400) |
| `machine-release` | `{"signal": ...}`: ends a hold or a freeze, else an offset | 204 | modelled |
| `machine-freeze` | `{"signal": ...}`: holds it at its last reading | 204 | modelled |
| `machine-offset` | `{"signal": ..., "by": "-4.5"}`: adds to each reading the model gives it | 204 | modelled |
| `machine-remove` | `{"component": ...}`: takes it, and what it carries, off the bus until a reseat, and cuts a flash of it; one that is a switch takes from the host [what is behind it](#a-switch-takes-what-is-behind-it); its pending image stays in it. A guest whose [slot names the part](serve.md#a-slot-with-a-part) is asked to let go of the device, and where [several slots name it](serve.md#slots-with-one-part), of the device in each: they go out together. A [BMC](#replace-the-bmc) that is out answers nothing | 204 | modelled |
| `machine-misseat` | `{"component": ...}`: it and what it carries train their links at most at their width seated badly | 204 | modelled, a part that is in (409 for one out) |
| `machine-link` | `{"component": ..., "width": 4}`: the lanes its link is set to train at, 0 for down | 204 | modelled, a part that is in (409 for one out) |
| `machine-link` | `{"computer": "host", "port": "eth0", "up": false}`: the link of a network port as its other end has it, down where that has no power, say, and `true` for up. The port is up only where its link is and its cable is in: neither act undoes the other. It holds as a pulled cable does, a snapshot holds it, and a computer has at most 64 down | 204 | modelled, a port as for `machine-cable`, and shown as there |
| `machine-links` | `{"links": [{"component": ..., "width": 4}, {"computer": "host", "port": "eth0", "up": true}, ...]}`: what `machine-link` does, to at most 256 links at one instant, in any order: a port that it puts up makes room for one that it takes down; one that is refused leaves them all as they were | 204 | modelled, parts that are in (409 where one is out), none named twice (400) |
| `machine-cable` | `{"computer": "host", "port": "eth0", "out": true}`: pulls the network cable out of a port, `false` puts it back; it stays out through power-offs, resets, a loss of AC and a move to another level, and a computer has at most 64 out | 204 | modelled, a port the system's `EthernetInterfaces` name by `Id` (400 for another); a controller with `network-links` shows its interface's `LinkStatus` as `LinkDown` meanwhile |
| `machine-condition` | `{"component": ..., "health": "critical"}`; `"warning"`; `"ok"` ends it | 204 | modelled |
| `alarms-set` | `{"name": ..., "when": ..., "health": ...}`: adds an alarm, or puts another in the place of the one of its name ([below](#set-an-alarm)) | 204 | modelled, a simulated BMC |
| `alarms-clear` | `{"name": ...}`: takes away an alarm that was set, and gives one of the platform's back as it was | 204 | modelled, a simulated BMC |
| `alarms-enable` | `{"name": ..., "enabled": false}`; `{"all": true, "enabled": true}` | 204 | modelled, a simulated BMC |
| `limits-set` | `{"signal": ..., "limit": "upper-critical", "number": "85"}`: gives a limit another number, or by `upper-hysteresis` and `lower-hysteresis` the limits of a side another hysteresis ([below](#change-a-limit)) | 204 | modelled, a simulated BMC, a limit that the signal has (400 for another); 409 where the limits would be out of order (`limit-order`), or the number is beyond what the sensor can tell over IPMI, or a hysteresis so wide that no reading would be back (`limit-range`) |
| `limits-clear` | `{"signal": ..., "limit": ...}`: gives the first number back, and without `limit` all those of the signal | 204 | as `limits-set` |
| `machine-os` | `{"computer": "host", "response": "honours"}`; `"ignores"`; `"delays"` with `"delay": "5s"` | 204 | modelled |
| `machine-console-write` | `{"computer": "host", "text": "login: "}`: the host writes it to its serial console | 204 | modelled, a host that runs (409 for one that is off, starting or in a reset, and for one that runs in a virtual machine, whose guest has the console) |
| `machine-console` | `{"computer": "host"}`: the host reads what was typed to its serial console, which no later read gives; empty for a host in a virtual machine, whose guest reads it | 200, `{"text": "..."}`, with the bytes as `base64` too where they are not UTF-8 | modelled |
| `machine-host-fault` | `{"computer": "host", "fault": ...}`: `post-hang` with `"state"`, a POST state it holds at; `settings-unconsumed`; `override-ignored-once`, whose ignored boot no Redfish resource shows, only the `boot-ignored` item of a snapshot's machine state; `no-bootable-device`, on a host that states `noBoot` | 204 | modelled, a host with a POST |
| `machine-host-clear` | `{"computer": "host", "fault": ...}`: a host fault, or `settings-apply-fails` | 204 | modelled, a host with a POST; for `settings-apply-fails`, a host whose settings may fail to apply (400 otherwise) |
| `level` | `{"bundle": "b2"}` | 204 | a modelled node serving a platform tree's own capture |
| `snapshot-take` | `{"name": "site-7"}`: a snapshot, kept until the next is taken ([below](#take-a-snapshot-at-an-instant)) | 204 | modelled, where `snapshot` is answered (409 as it is otherwise) |
| `schedule-add` | `{"after": "5m", "act": ..., "body": {...}}`, or `"at"`, an instant, in place of `after` | 200, `{"id": 1, "due": ...}` | any node |
| `schedule-clear` | `{"id": 1}` or `{"all": true}` | 204 | any node |

`level` is not a machine act: it moves the node to another bundle of its platform tree. A node serving a capture of its own
(`--replay`, with `--platform` or without it), and a node with an identity of its own (`--count` above 1, a `--deployment-id` or
`--identity`), have no such route.

`controller-reports` with `stopped` is a controller whose report service hangs: its metric report entries keep the values
and `Timestamp`s they held, with nothing to mark them stale, while the machine and every other read move on. An entry
captured with no `Timestamp` is read live and does not stop. `running` takes the entries up again from the first refresh
due after it, never one missed, nor one due at that very instant. A reboot of the controller restarts its report
service, so these end a stop: `controller-reset`, `controller-factory-default`, a client's own `Manager.Reset`, an AC loss
or cycle, a move to another level, and the node's own restart after a panic; a restore ends it too, and no snapshot holds
one. On a relayed controller down after a panic the act is taken, 204, and changes nothing a client sees: the controller
stays down, and the `controller-reset` that brings it back ends the stop.

A link shows the width set, capped by the faults standing on its part: none while the part is out, its width seated
badly while it sits badly, and none while [a switch that it is behind](#a-switch-takes-what-is-behind-it) is broken; a
reseat sets the width back to the link's own. A guest whose [slot names the part](serve.md#a-slot-with-a-part) is asked to
let go of its device at a width of 0, and sees no other width. An offset set under a hold or a freeze shows once a
`machine-release` ends the hold; a second release ends the offset. An offset
the signal's range cannot take, such as one that could drive it past the largest number it can be written as, from the
value it was given where it is an input given one, is refused 400, and so is one written with a leading zero or as `-0`,
and any of a signal that the hardware file fixes in exponent form, or that goes on from what it last read, as a `counter` and a
`hysteresis` do.

A computer has a serial console: the bytes its host writes to it, and the bytes typed to the host. With no host behind
it, you are the host. The console keeps the last 64 KiB written, through the host's power, its resets, a loss of AC and a
controller's reset. The host holds 4 KiB typed and not yet read, and takes no more until you read it. A host that is not
running takes nothing typed, and one that powers off, resets or loses its AC loses what it had not read. A scheduled
`machine-console` reads what was typed and discards it. A `text` is UTF-8 in JSON, so write a control character as its
escape: `"\r\n"`, `"\u001b[0m"`.

Two more writes are no acts, and take a snapshot as their body: `POST /admin/v1/restore` puts it back, and
`POST /admin/v1/restore/check` only says whether that [would be refused](#ask-before-a-restore). Both answer 204.

"Modelled" means a node served with `--platform`. On a node that only replays a capture those routes are not there, and
the API answers 404. The names in a body, such as `host`, `feed-a` and `bmc`, are the ones the platform tree gives; the
values above are those of the test roost's `boot` platform. A string member is never empty and a member the act does not
list is refused. Each kind of fault takes its own members, listed in [operator-api.json](../reference/operator-api.json).

### A token that may only read

A node can have more tokens, for people and programs that look and change nothing. `TYTO_ADMIN_READ_TOKEN` gives one, or the
file that `--admin-read-token-file` names gives up to 64, one per line; empty lines and lines that begin with `#` are passed
over:

```
# the dashboard
example-token-of-the-dashboard
# the class of this week
example-token-of-the-class
```

Each has at least 16 characters, and none may be the admin's or there twice. Take a line out while the node runs, and that token
ends while the others go on. Without either setting there are none, and nothing else changes.

The file is read again as calls come. One that is gone by then, or that the node cannot take, as with a line that is too short,
ends no token: those of the last good file go on, and the node says so once on standard error. An empty file is a good one, and
ends them all. To be sure that a token has ended, make a call with it: the answer is a 401.

Such a token is enough for every read above but `snapshot`, `snapshot/taken` and `schedule`, for the questions in
[GraphQL](#ask-in-graphql), and for the document at `openapi.json`, which says of each call whether it is, as
`x-read-only-token`. Any other call is answered with 403 and `{"reason":"read-only"}`, before its body is read, and changes
nothing. What may be a secret is left out of the answers:

- **The `seed`**, not in `status` and empty in `machine/changes` and `machine/structure`, since the tokens of sessions over
  Redfish are drawn from it. A reader can tell that a node was started anew only by a `life` or a `seq` that is lower than before.
- **The value of a setting** (`<computer>.staged.<name>` and `<computer>.setting.<name>`), which can be a password, **and the
  address of an attached image** (`<computer>.media.<slot>`), which can have one in it. The key is there, with the `validity`
  `withheld`, in GraphQL too. In the `desync` block of `status` its `truth` and `belief` are null.
- **What an alarm says of such a value**: the text that it waits for (`is`), the `value` at which it stands and the message of its
  log entry in GraphQL, and in the state all that was set for an alarm (`a:<name>`). That an alarm stands, and since when, is told.
- **The value of a pin** in `status`, which is null: with `--replay-writes=pin` a client can have written it.

## Worked examples

These ran against `tyto serve --roost testing/roost --platform boot`, with the account `admin` of the accounts file.
`R` is the Redfish address.

```
R=https://127.0.0.1:8443
power() { curl -sk -u admin:example-password-1 $R/redfish/v1/Systems/1 | grep -o '"PowerState":"[A-Za-z]*"'; }
```

### Advance the clock

The node runs on its own clock, which you can step. The operator API gives every instant in UTC, with as many decimals of a
second as it has, so compare two as times and not as texts. Every timer in the model, such as a controller's boot or a host's
power delay, runs on it. `by` is a Go duration, a positive one of at most 24 hours. An advance that would take the clock past
the last second of the year 9999 is refused 400 before it moves the clock or fires an entry.

```
$ curl -s -H "$AUTH" -d '{"by": "90s"}' $O/clock/advance
{"now":"2026-12-08T20:00:45.61057431Z","scale":1}
```

`clock-scale` makes the clock run faster, or slower, than the wall: `{"scale": 2}` doubles it. At
`{"scale": 0}` it stands still: requests are answered, nothing falls due, and only a `clock-advance` moves it, until another
`clock-scale` sets it going. A scale of `-0` is `0`.

A node that runs its host in a virtual machine refuses both acts with 409, since the guest's RTC runs at the real rate. It
refuses a schedule entry of `clock-scale` too, and does not start with a schedule that holds one.

### Press and hold a machine's button

The power button of a computer that is off turns it on. Pressed on one that runs, it asks the computer's OS to shut
down, as a graceful shutdown does, and the OS answers as `machine-os` sets it: it honours the press after its time,
delays it, or ignores it, and a computer whose OS is not yet up ignores it too. A host run by `--vm` is the exception:
the press goes to the guest in any state of its boot, and the guest answers it or not. The program of `--host-program`
is sent a SIGTERM. A computer with no host, no OS to ask, turns off at once. Holding the button,
`machine-button-hold`, turns a computer that runs off whatever its OS does, and one that is off on, as pressing it
does. Neither is ever refused: where the hardware will not carry it out, it is answered 204 and nothing happens. The
same holds of the other two buttons of the front panel, `machine-reset-button`, which resets a computer as a
controller's host reset does, and `machine-nmi-button`, an NMI. A controller's request of either is refused where the
machine's rules say so; the button is not. On a node that runs its BMC's firmware, the firmware sees each press on the
button's line, for a quarter of a second, and a hold for five seconds.

Neither finishes at once: the host takes the power delay of its model, and the clock has to pass it.

```
$ power
"PowerState":"On"
$ curl -s -o /dev/null -w '%{http_code}\n' -H "$AUTH" -d '{"computer": "host"}' $O/machine/button-hold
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

A snapshot holds no firmware update and no task. A restore abandons each update that is not over, whatever its phase, an image
still being fetched too, and drops every task: nothing of them reaches the machine it put back, and the controller is free
for another. A flash that the machine was at when the snapshot was taken goes on, with no task to show it.

A snapshot bears secrets: each account's password digest, BIOS settings as they were staged or applied, passwords
included, and, where a certificate was replaced, the replacement's private key in clear PEM. Keep a snapshot file as
you would keep that key.

Where the platform serves IPMI over LAN, at any of its bundles, a snapshot holds of each account what IPMI needs but its
password. So after a restore an account that was created, or whose password was changed, while the node ran logs in over
Redfish but not over IPMI, [until its password is set again](ipmi.md#who-cannot-log-in). A restore ends every IPMI session.

The machine here is off, as the hold example left it. Take a snapshot, power it on, then restore:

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

A restore is one instant to the node's clients: the requests under way are answered first, on the state before it, and
those that come while it waits for them wait too, then are answered on the state it restored, or on the old one where
it is refused. A slow client never holds the restore up, nor a move. A request whose body is still streaming in, such
as a firmware upload, is cut at once. An answer being sent is cut where its client has not read it within one
[`guard`][roost: roost.md#profiles-defaults-and-imagesprofile], 10 s unless the profile says otherwise, of when
the restore began to wait; one still being made then is waited for, and has one guard from when it begins to be sent.
A snapshot the node refuses is refused before that: it waits for nothing and cuts nothing. The operator API stays open
meanwhile, so a request waiting on the node clock can be let through with a `clock/advance`.

A restore gives the machine as it was at the snapshot, resumed at the node's own now, which may be earlier or later
than the snapshot's: a node started afresh, or another run, takes it all the same. What was pending keeps what was left
of it at the snapshot: a timer of the machine, an account's lock and its window of failed logins, a desync rule's
window and its deferred effects. History keeps its instants: a metric report entry's date, and when a desync effect
applied or was refused. On a clock behind the snapshot that history is dated after now, as on a BMC whose clock was
set back, and a report entry takes its next refresh at the node's now.

A snapshot whose firmware is that of one other bundle takes the node [to that bundle](#move-to-another-bundle) as part of the
restore, before the machine is put back, so nothing of the snapshot is dropped for the rules of the bundle that the node was at.
The connections of the clients are closed then, as at any move, and the firmware steps do not judge it. Where no bundle or
several state the firmware of the snapshot, the node takes it at the bundle that it is at, whole or not at all: a value, a
report entry or a log that this bundle has no place for refuses it. Move the node to the snapshot's bundle with `level` first.
A controller that the bundle holds dark is put back as the snapshot has it, and as a new one where the snapshot has none.

A snapshot holds nothing of a console. A restore drops what was typed and not read, and leaves what the host wrote.

Nor does it hold how often each computer lost its power, which the machine counts so that a BMC run from its firmware sees each
cycle. The count goes on over a restore, and the restore itself adds nothing to it.

A node that runs its host as a virtual machine (`serve --vm`) or runs a program as its software (`serve --host-program`)
holds no process in a snapshot, so it answers `snapshot` with 409
while the computer is on or changing its power (a power-on or power-off waiting, or a reset), and `restore` with 409 under the same
condition and for a snapshot that holds the computer so. Take it with the computer off, as the example above does.

On a node that does not model a machine, such as a replay, the machine and controller routes (all but
`controller/session-timeout`), the calls of snapshots, `restore` and `restore/check` answer 404.

#### Ask before a restore

To put several nodes back together, ask each of them first, so that none is changed where one would refuse:

```
$ curl -s -o /dev/null -w '%{http_code}\n' -H "$AUTH" --data-binary @snap.json $O/restore/check
204
```

The answer is the one that `restore` would give now, with the same reasons, and the node stays as it is. A node may change between
the two calls, by a power-on say, so `restore` judges the snapshot again.

#### Snapshots of another release

A snapshot has two format numbers: `format`, of the whole, and `machine.format`, of the machine's part. A node takes the `format`
that it writes, and the `machine.format` that it writes or the one before. No release promises to take a snapshot across a change
of either number. With the same numbers a snapshot is still checked whole: it has to be of the same platform, name the controllers
that the bundle serves, and hold only what this node's machine and controllers could hold. So one is refused too where the platform
tree has changed under it. Ask with `restore/check`.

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
bundle, and the state is taken after them; a body still streaming in, and an answer that its client does not read
within one guard, are cut, as [at a restore](#take-a-snapshot-and-restore-it). A request that comes during the move
waits for it: once the node has moved, its connection is closed unanswered, and the client reconnects to the new
bundle; where the move fails, it is answered at the old bundle in its session. A call that names the bundle the node
is at answers 204 and changes nothing. Where the tree has a `firmware-steps.yaml`, a bundle it does not let follow the
one the node is at answers 409 and changes nothing; the node's start is not judged.

The move leaves the active slots of each firmware the new bundle's `components` state holding the versions it states, as
a node started at that bundle holds them.

A node also moves itself. When a firmware slot becomes active, whether a controller's reset realised it, `machine/firmware`
wrote it or a `restore` brings it back, the node moves to the one bundle whose `components` versions are the machine's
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
  relayed controller down after a panic (down until a `controller/reset`, or a `controller/factory-default`, which also
  clears what the controller stores), the request logs, the clock, the node's
  identity and accounts, the faults in force, the session timeout the operator set, and the failures and unmodelled
  writes `status` lists.
- Lost, as in a restart of the controllers: every session and every pin.
- Lost where the new bundle's family states `accountsByName`: an account that a client made with a name that makes no segment of
  a path, such as `a b`. A `restore` of a snapshot with such an account is refused.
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

The controllers are powered by the machine. `machine-ac-loss` takes the AC from the feed: the computers lose their power, and the
controllers go dark with them. While the AC is lost the BMC answers nothing at all: it drops every connection unanswered, a
write or a login included, and every session ends. `machine-ac-restore` brings the AC back; the computers stay off, unless the
hardware file has one start with the AC, and each controller boots as after its reset, for the boot its platform's wiring gives
(30 seconds where it gives none), so advance the clock past it before the next read. Log in again: the sessions from before the
loss are gone. `machine-ac-cycle` is a loss and a return in one instant: the controllers lose their sessions and boot. The
computer that it names starts again if it was on. The computers of a machine have the same AC, so every other one loses its power
too, and stays off as after any loss, unless the hardware file has it start with the AC. A write
under way when the AC changes lands before the change, and one still waiting is dropped; only a read already under way may be
answered across it.

A machine with several external feeds, one for half of its power supplies and one for the other, has AC while one of them is
left. The loss of a feed takes the power of the parts that no other source feeds, and of what has its power through them: what
they carry that has no chart of its own, and what is charted under them. A source that is itself a part, such as a supply that
feeds the fans, feeds while it has power; one that is pulled or failed goes on feeding. The computers, the controllers and their
sessions go on. A supply without input counts as a failed one does for the constraints of the hardware file: with too few left
they refuse the requests that they name, and what runs goes on running. The BMC shows it where the platform binds the `power` of
a supply, as its `LineInputStatus`, the health of its redundancy set or the state of an IPMI sensor. Only the loss of the last
feed is the loss of the AC above, in whatever order they go, and the first one back returns it, to the parts that this feed
feeds. Each later one is an AC cycle to its own parts alone: firmware that waits for one becomes active in them. One that is
charted under a computer comes on with it where the computer is on, and else with its next power-on. `machine-ac-cycle` takes
and returns the feeds that the machine has at that time, and a lost one stays lost.

Give each part that a feed can leave without power a `power` region in its chart. One without has signals that read as unpowered
while its feed is lost, but it still counts as working for the PCI functions that a host sees, for a VM and for a reseat, which
go by the power of the part that carries it or of the host.

A snapshot taken while the AC is lost restores with the controllers dark; one taken with AC restores them up, with no
boot. A feed that was lost beside another is lost again.

### A new part has its own numbers

A row of the platform may give a part, beside its serial number, its part number, UUID, node GUID, and the MAC address and GUID
of each port: `q:card1.part-number`, `.uuid`, `.guid`, `.mac.P1`, `.guid.P1`. The machine holds each, and every place of a
name shows it. A MAC address, a GUID or a UUID is one number in whatever notation: each place shows it as the capture writes it
there, with its separators, its case, `0x`, and what is around it, as in `ACC-<uuid>` or `eth0 <mac>`, and `machine` and the state
port of a guest tell it as the first place does, by path. Blanks at the ends of a serial number or a part number are notation too:
they are not told, and a place that pads its number to a width pads that of a new part to it, and cuts none that is longer. Two
numbers at the places of one name are refused at the start.

After a `machine-replace` the part number is the old part's, as it is the model's, unless you state another, and all the others
are new. State those that matter in `identity`, each by its name after the part's, as `part-number` for a card of another model. This one ran against
`tyto serve --roost testing/roost --platform integrity --bundle b1`:

```
$ curl -s -H "$AUTH" -d '{"component": "nic1", "serial": "SYN-NIC-0002", "identity": {"mac.P1": "02:00:5E:00:30:01"}}' \
  $O/machine/replace
```

- **`serial` may be left out.** The new part's is then drawn in the form of the old one's, a letter for a letter and a digit
  for a digit, and is none that a part has, or had when the machine started. `machine/changes` tells it at the part's key, as
  `q:nic1.serial`, and the other numbers go by it as by one that is stated. Another part comes with each call: to put one in
  again, state its serial number.
- **One that is not stated is drawn**, from the node's seed, the new serial number and the number that the node started with. So a
  part that is put in again, by its serial number, has the numbers that it had, and the part of the start those that the node started
  with, or that were [set up](#set-the-numbers-up-before-the-first-boot) before the first boot, whatever is stated beside. One that was stated is to be stated again. A drawn MAC address is a locally administered one, and
  no address that another part has is drawn.
- **Addresses keep their distances.** All of a part's MAC addresses that have one maker's prefix, the first three bytes, move by
  one distance: where P1 ended in `20:01` and P2 in `20:02`, P2 is still the one after P1. A GUID with `0300` or `fffe` in its
  middle counts as the MAC address that it is made from, and is made so from the new one. So a node GUID that was one less than
  the port's still is. Of any other GUID the first five bytes are the prefix. The last three bytes count round: after
  `ff:ff:ff` comes `00:00:00`, and the prefix stays. UUIDs are drawn each by itself.
- **Scattered addresses come in a row.** Where a part's addresses at the start are not all of one maker and less than 256 apart, as in
  most sanitized captures, their distances are no card's. The new part has them one after another: the MAC addresses by the
  names of the ports, P10 after P2, each GUID that is made from one with it, and behind them the other GUIDs, the ports' before
  the card's. GUIDs without `0300` or `fffe` are judged by themselves and have a row of their own. A snapshot of a process that
  started without the first of them brings its numbers as they are, and those that it lacked are put in the row around them:
  they are then not the ones that this process would have drawn.
- **The others follow an address that is stated.** The call above moves P1 from `02:00:5E:00:20:01`, so the
  port's GUID goes from `02005e0300002001` to `02005e0300003001`, and the node GUID from `02005e0300002000` to
  `02005e0300003000`. The MAC address of a second port would do the same. A stated GUID leads in the same way, if it is
  made as the old one was. Of several stated for one prefix each holds, with the GUIDs made from it, and the rest follow the
  one whose old address was the lowest, a MAC address before its GUID, or the first of a row. One that would come to an address that the machine has
  already is drawn. Where nothing of such a row or prefix is stated, all of it is drawn.
- **A snapshot or a [move](#move-to-another-bundle) keeps this** where the process knows the old number of an address that it is
  given. A process that started without that number takes the address as it is, and draws the ones that it lacks.
- **A text that is no such number**, as `N/A` or zeros, stays as it is unless a number is stated.
- **400** is the answer to a name that no row of the bundle gives the part, to `serial` in `identity`, to a blank part number, and to
  a text that is not one number of the name's kind, in any notation, a MAC address that is a group's, or a GUID that is made from
  one. So it is to a serial or part number with a control character or of over 4096 bytes. The answer names the part and the
  number, as that to a [change of a number](#change-the-numbers-of-the-hardware) does. An address that another
  part has is accepted, unlike at the start: two cards with one address are a fault that you may want.
- **What follows a MAC address**: every place bound to it, the state port of a guest, IPMI's LAN configuration where it is the
  controller's, the card of a virtual machine from its next power-on or reset, which a reboot by the guest's own OS is not, and a
  network port of an emulated BMC from its next start.
  What keeps the address that it had: a place that no row binds, as the device path of a boot option, unless a number of the
  part was [changed](#change-the-numbers-of-the-hardware) before, and the file of `--inventory`, which is written at the start.
- **[Another bundle](#move-to-another-bundle)** may have rows for other numbers. The numbers that the machine holds go
  with it, those of a part that was never replaced too, though the captures of the two may differ. A place with a row shows the
  number held, and one without shows the capture, but for a number that was
  [changed](#change-the-numbers-of-the-hardware). Where a row gives a number that the machine does not hold yet, it is that of
  the bundle's capture, or a draw where the part was replaced. The serial number that the new bundle's capture has brings back
  the numbers of that capture, the part number too.

### Replace the BMC

A controller that the hardware file lists as a component, a BMC or one behind it, can be taken out, put back and replaced like
any part, while the computers run. A new one knows nothing of what was done to the old one. This ran against
`tyto serve --roost testing/roost --platform relay --bundle b1 --seed 5eed`, whose Redfish service is at `$B` and which has the
account `admin` with the password `admin-pw-1`. Another seed draws other numbers:

```
$ curl -sk -u admin:admin-pw-1 --data '{"UserName": "lab", "Password": "lab-pw-0123", "RoleId": "Operator"}' \
  $B/AccountService/Accounts | jq -c '[.UserName, .RoleId]'
["lab","Operator"]
$ curl -sk -u lab:lab-pw-0123 $B/Managers/1 | jq .SerialNumber
"SYN-BMC-0001"
$ curl -sk -u admin:admin-pw-1 -X PATCH --data '{"Password": "changed-pw-1"}' $B/AccountService/Accounts/1
$ curl -s -H "$AUTH" -d '{"component": "bmc"}' $O/machine/replace -w '%{http_code}\n'
204
```

Once the new BMC has booted, the account that was made is not there, the changed password is refused and the one of the start
holds, and the serial number is another:

```
$ for login in lab:lab-pw-0123 admin:changed-pw-1 admin:admin-pw-1; do
    curl -sk -u $login $B/Managers/1 -o /dev/null -w "$login %{http_code}\n"
  done
lab:lab-pw-0123 401
admin:changed-pw-1 401
admin:admin-pw-1 200
$ curl -sk -u admin:admin-pw-1 $B/Managers/1 | jq .SerialNumber
"RBD-QBR-7064"
```

A hardware file that has no such component needs a line for it, `bmc: {kind: bmc}` under `components`, and no row for its serial
number. With that line in a copy of the test roost, this ran against
`tyto serve --roost /tmp/roost --platform counted --bundle b1 --seed 5eed`.
A client has set the `ServiceIdentification` of the manager, and the log has an entry of its own:

```
$ curl -s -H "$AUTH" -d '{"controller": "bmc", "log": "events", "entry": "note"}' $O/controller/log
$ curl -sk -u admin:admin-pw-1 -X PATCH --data '{"ServiceIdentification": "rack 9"}' $B/Managers/1
$ seen() {
    curl -sk -u admin:admin-pw-1 $B/Managers/1 | jq -r .ServiceIdentification
    curl -sk -u admin:admin-pw-1 $B/Managers/1/LogServices/Events/Entries | jq '.Members | length'
    curl -sk -u admin:admin-pw-1 $B/Managers/1/EthernetInterfaces/1 | jq -r .MACAddress
    curl -sk -u admin:admin-pw-1 $B/Chassis/1 | jq -r .SerialNumber
  }
$ seen
rack 9
3
02:00:5E:00:00:08
SYN-CHS-0001
$ curl -s -H "$AUTH" -d '{"component": "bmc"}' $O/machine/replace
$ seen        # once it has booted
rack 7 unit 3
0
02:5A:5A:D7:8A:5E
SYN-CHS-0001
$ curl -s -H "$AUTH" -d '{"component": "bmc", "serial": "SYN-BMC-0002",
  "resources": {"/redfish/v1/Managers/1/EthernetInterfaces/1": {"mac": "02:00:5E:00:40:01"}}}' $O/machine/replace
```

- **It boots as after a return of the AC**, and answers nothing until then. Its accounts and passwords are those that the node
  starts with, on Redfish and IPMI alike, and its settings are those captured. It has no session, task, subscription, log entry,
  attached media, load, pin, [desync](#desync-a-controller-that-reports-state-out-of-step) or waiting update of the old one. The
  certificates that clients gave the old one are gone too, which a reset to factory keeps.
- **The computers run on**, and what they were told stays with them: BIOS settings that wait for the next boot do too, unless the
  hardware file says that the BMC holds them. The next boot's target that a client set is gone with the BMC.
- **The serial numbers and UUIDs of the system and the chassis stay**, and the FRU data that IPMI shows of them. They are on the
  mainboard or in a FRU of its own, and not on the BMC. So a UUID that the manager shows and the system has too stays.
- **Its own numbers are new**: the serial number, and the MAC addresses and the UUID at the resources of its manager that no part
  and no system shares. What is not stated is drawn as for [any new part](#a-new-part-has-its-own-numbers), from the serial number:
  a drawn MAC address is a locally administered one that the machine has nowhere else. The serial number that the first one had
  brings all of its numbers back, but nothing else of it. Which one is the first, and with what numbers, goes by the
  [first boot](#set-the-numbers-up-before-the-first-boot) as for any part: numbers that were set up are the first one's.
  A place that holds a placeholder, such as `N/A`, keeps it unless a number is stated. One that was given a number since goes
  with the rest: the next BMC has another one there.
- **`resources` states them** in the form of [`machine-identity`](#change-the-numbers-of-the-hardware), by the path of the resource
  and the name of the number, since no row names them. One that is not the controller's own is a 400, as is `resources` for
  a part that is no controller. A number that a row does give the part goes in `identity`. A `serial` beside another serial
  number for the same BMC in `resources` is a 400, `contradicted`. A MAC address that another port has is accepted.
- **The firmware version is the old one's**, as for any part. `machine-firmware` sets another.
- **Taken out**, by itself or with the board that carries it, it answers neither Redfish nor IPMI, as one without AC. The computers
  run on, and nothing that only it does happens: no client can switch their power, and its log misses what goes on. For a
  controller behind the BMC, the BMC answers as for one that is down. `surface-set`, `controller-log`,
  `controller-reset` and `controller-factory-default` on one that is out are a 409, `absent`, and fail so in the schedule.
- **`machine-reseat` puts the same one back**, with its accounts, settings, log and numbers, as after a loss of AC.
  `machine-replace` puts a new one in the empty place.
- **An update that it was writing is cut**, in whatever part, with what the [hardware file][roost: roost.md#hardwareyaml]
  says of an interrupted one. What waited in its own firmware is dropped with it.
- **What tyto keeps of the run stays**: the requests, the schedule, the armed protocol faults and the list of updates.
- **An emulated controller is taken out and replaced in the same way**, and so is a part that carries one. Its emulator stops as it
  goes out, and nothing starts it until it is back. Put back, it starts on its flash as it left it. A new one starts from a fresh
  copy of its image, and what the old one had stored is deleted: its serial number brings its numbers back and not its content. A
  number that is [the firmware's own](#change-the-numbers-of-the-hardware) cannot be
  stated: that is a 409, `emulated-own-number`. [emulate.md](emulate.md#take-an-emulated-controller-out) has the rest.

Some of this is taken to be so of real hardware, and was not measured on any: that computers run on while a BMC is pulled, that
this cuts what it was writing into other parts, that the target of the next boot and the attached media go with it, and that BIOS
settings which wait do not. The firmware version of a new BMC is the old one's by tyto's rule for parts. The settings, accounts
and certificates of the capture count as what a new BMC starts with, and the log entries and subscriptions of the capture as the
old one's. A new BMC has none of these after a restore or a move to another bundle either, nor once it counts as the first one by
`machine-baseline`.

### Change the numbers of the hardware

`PATCH machine/identity` gives the hardware that is in the machine other serial and part numbers, UUIDs, MAC addresses and GUIDs,
where `machine-replace` puts another part in. Nothing is taken out or loses its power: faults, holds, readings, firmware and
updates under way stay. `GET machine/identity` lists what can be changed. This ran against
`tyto serve --roost testing/roost --platform counted --bundle b1`:

```
$ curl -s -H "$AUTH" $O/machine/identity | jq .
{
  "parts": {
    "card1": {
      "serial": "SYN-CRD-0001"
    },
    "chassis": {
      "serial": "SYN-CHS-0001"
    }
  },
  "resources": {
    "/redfish/v1/Chassis/1": {
      "part-number": "CHS-100"
    },
    "/redfish/v1/Chassis/1/PCIeDevices/Card1": {
      "part-number": "CRD-300"
    },
    "/redfish/v1/Managers/1/EthernetInterfaces/1": {
      "mac": "02:00:5E:00:00:08"
    }
  }
}
$ curl -s -H "$AUTH" -X PATCH -d '{"resources": {"/redfish/v1/Managers/1/EthernetInterfaces/1": {"mac": "02:00:5E:00:40:01"}}}' \
  $O/machine/identity -w '%{http_code}\n'
{"resources":{"/redfish/v1/Managers/1/EthernetInterfaces/1":{"mac":"02:00:5E:00:40:01"}}}
200
```

From then on the BMC's interface has that address, over Redfish and in IPMI's LAN configuration.

- **`parts`** has the numbers by the names of [`machine-replace`](#a-new-part-has-its-own-numbers) and `--identity`: `serial`,
  `part-number`, `uuid`, `guid`, `mac.<port>` and `guid.<port>`.
- **`resources`** has them by the path of a Redfish resource that the node serves: `mac`, `serial`, `part-number` and `uuid`,
  for its `MACAddress` (or that of its `Ethernet`), `SerialNumber`, `PartNumber` and `UUID`. It needs no row of the platform,
  so it reaches the BMC's own address and the interfaces on the board. Where a row does give the place to a part, the call
  changes that part's number. `GET` lists such a number under the part alone.
- **All of it is taken or none, and what is not named stays.** What `GET` gives can be edited and sent back: a number that is
  what it was changes nothing. An address of a part given as it is stays, by the part or by a path, and leads no other.
- **The addresses of a part follow one that changes**, by the rule of a new part, but from the numbers that it has now.
  Unlike there, a stated serial number draws no others. An address given by the path of a resource that no part has leads no
  other.
- **One number changes wherever the capture has it as one**: `PermanentMACAddress` where it is the same address, or a UUID
  that the service root, the system and the manager share. A place whose name tells what its number is, as `UUID` or
  `SerialNumber`, has one of that kind only, whatever text another number has. A MAC address or a UUID changes inside a longer
  text too, but a serial number only where it is all of the text, in the same case: `--count` also rewrites one inside a text.
  A part number, which others of the model have too, changes only at the place named. So does a placeholder: `N/A` or zeros,
  and for a serial number any text of fewer than four characters, with no digit, or of one character repeated. Two parts whose
  serial numbers the capture has alike have one, which the path of either gives.
- **A place that no row binds shows a part's number as the part has it** from the first change of one of that part's numbers on,
  also after a `machine-replace`. Before that it keeps the captured one, whichever part is in, but for a
  [controller](#replace-the-bmc), whose number it shows from the first replacement on.
- **At once**: Redfish, the FRU inventory and LAN configuration of IPMI, GraphQL, `machine`, `machine/changes` and the state
  port of a guest. **At the next start**: what a computer that runs was started with. A guest has a new serial number or UUID
  of its system from the next power-on or reset that a client, the operator or the machine makes, and so has its
  network card a new MAC address. A reboot by the guest's own OS brings neither, unless the boot has a request or an order to be
  given.
  The device of a slot with `control` is told the numbers of its part before its next connection. An interface that had no
  usable address when the node started has no card, and gets none by this.
- **The numbers stay** through a loss of AC, a reset of a controller, a reset to factory and a move to another bundle, and a
  snapshot holds them. After the first boot, a `machine-replace` gives the new part the numbers that it would have had without
  the call, but for the part number, which stays. The serial number that the part started with brings back all that it started
  with. Before the first boot the call changes [what the part started with](#set-the-numbers-up-before-the-first-boot).
- **What a client wrote** to such a place, as to the `MACAddress` of a BMC's interface where the platform lets it, shows over
  the number until such a call changes the number, given itself or following another. A pin shows over both.
- **400** has the part or the resource, and the name, but never the text: `{"reason": "invalid", "part": "nic1", "name":
  "mac.P1"}`. It is the answer to a part, a path or a name that is not there, and to a text that `machine-replace` refuses.
  `contradicted` is two new texts for one number. An address that another part has is accepted.
- **409, `too-many-numbers`**, is the answer to a change after which the machine would hold more than a snapshot can. It is of
  the whole call and names no number.
- **What is the machine's can be changed beside an emulated controller too**: the serial numbers and UUIDs of the system and the
  chassis, the MAC addresses of the computer's interfaces and the numbers of parts, by the path of a resource as well. A guest has
  them at its next start, and a FRU device in an EEPROM at once.
- **An emulated controller itself has the numbers that its board has a place for**: the MAC address of a network port, and the texts
  of a FRU device in an EEPROM ([emulate.md](emulate.md#what-the-machine-owns-and-what-the-firmware-does)). The machine has a new one at
  once. The firmware has an address from the controller's next start, as `controller-reset` is one, and no call starts it by
  itself. Until then `GET` and the answer to a `PATCH` name it under `waiting`, by the controller and the path:
  `{"waiting": {"bmc": {"/redfish/v1/Managers/1/EthernetInterfaces/1": ["mac"]}}}`. Any other number that is the
  controller's, as a new one would [bring it](#replace-the-bmc), is the firmware's own: `GET` leaves it out, and a `PATCH` of it is a
  409, `emulated-own-number`.

### Set the numbers up before the first boot

The machine remembers the numbers that its hardware started with: from those a new part's are drawn, and the serial number among
them brings the first part back. Until a computer boots for the first time, `machine-identity` changes these too, so a program can
give a machine its numbers after `tyto serve` has started and before anyone uses it.

- **The first boot** is the first power-on, reset or power cycle, of any computer of the machine, that begins a POST. It comes from
  the operator, a client of a BMC or a guest that resets itself. A computer that is on when the node starts has not booted yet. A
  loss of AC, a computer that goes off, a reset of a controller and one to factory are no boot.
- **After it** a call changes only what the hardware has now, as a fault or a repair does.
- **A `machine-replace` is always a change**, before the first boot too: the part that was swapped out stays the first one, and
  `machine-identity` then changes the numbers of the new part alone.
- **`machine-baseline`** ends the setup without a boot. The numbers and the parts that are in count from then on as those of the
  start, a part that is out included. It changes no number. After it, or after the first boot, another one is a 409,
  `baseline-frozen`.
- **`{"again": true}`** takes the present ones at any time, so that no difference to an older start is kept. The first serial number of
  before is then one like any other.
- **`machine` and `machine/changes` tell of it** by the key `q:node.baseline`, which is not there while the machine is set up. The
  first boot gives it the value `0`: the numbers of the start stay those that were set up. Each `machine-baseline` adds 1: the
  numbers of that instant are those of the start from then on, and no part counts as another than the first.

A snapshot holds whether the machine has booted, and the numbers of its start where they are others than those that the process
started with. A restore takes both from it. One of an older tyto counts as that of a machine that has booted. An older tyto refuses
one that this tyto took.

### A switch takes what is behind it

Where the platform tree has a [PCI layout][roost: roost.md#pcicomputernameyaml] for the computer at the node's bundle, a port or
a switch that it names as a `part` takes from the host all that is behind it while it is broken: out, by itself or with its
board, dead after a flash, with its link down, or without power while the computer is on or going off. The `hardware.yaml` need
not say that it carries them, as `board` does. The layout need not be shown to a guest, nor need there be one.

- **The parts behind it are in, and have their power.** They have no fault of their own, no flash of theirs is cut, their signals
  read on and a power constraint counts them, as a controller has wires of its own to them. The host's way to them is lost: the
  `link-width` of each is 0, its `link-set` stays, and a guest's [slot](serve.md#a-slot-with-a-part) loses the device.
- **Mended, all of it is back at once**, each link at the width that it is set to, and a slot's device likewise. What a guest is
  shown of the layout itself changes only [when QEMU next starts for it](serve.md#the-pci-layout-in-the-guest).
- **Another way is enough.** A part with functions behind several bridges has its link while one of the ways is whole. A
  function whose parent the layout leaves unsaid tells of no way.
- **A part in the layouts of two computers** has one `link-width`, which stays up while either computer has a way to it. The slot
  of a guest goes by the way of its own computer alone: with that cut it loses the device, whatever the width says, and with
  only the other's cut it keeps it.
- **Fewer lanes.** A switch that trains at fewer lanes leaves the links behind it as they are, as each link of PCI Express
  trains by itself: what goes through it is slower, which tyto does not show. But a port that is a part of its own, a single
  function, has one link with what is in it: while it trains at fewer lanes than its own, so does that.
- **What the layout does not name** loses nothing: a bridge with no `part` never breaks, and a part that none of the functions
  names is behind nothing. A part with no link in `hardware.yaml` has no key that shows the loss, though a guest's slot loses its
  device.
- **A device whose function 0 is a part that is out** has its other functions still, until a guest next starts and does not look
  for them.

This is simpler than a tree of PCI Express in three ways:

- **The links behind a switch whose own link to the host is down** stay up in such a tree, where they are only out of the host's
  reach. Here each shows 0, as the width is what tells that the host has lost the part.
- **A broken switch's own width** is 0 where it is out or its link is down. One that is dead or without power shows its width as
  it was, though its link would be down too.
- **A port and the card in it** are the two ends of one link, and would show one width. Here each has its own. The card's follows
  a port that is a part of its own, down to no lanes, but the port's never follows the card's: with the card out or set to fewer
  lanes, the port shows what it did. A port that is one of a switch's functions has no width of its own to show.

### Follow the machine

`machine` answers everything the node's machine holds, by the keys a snapshot names it by: a region of a part (`host.power`),
a signal (`q:card1.temp0`), a number of a part (`q:card1.serial`), the value a signal was given from outside (`i:shelf.output`), a
fault (`f:card1.absent`). A value that cannot be read has a `validity` in place of its `value`, as `unpowered`. It is what the
machine is, whatever a controller shows of it. Only that a part was replaced is not told there: a snapshot alone holds it.

To follow it, read `machine` once, or `machine/structure`, then ask for the changes after its `seq`, and again after the `seq` that each answer gives:

```
$ curl -s -H "$AUTH" "$O/machine/changes?after=41"
{"now":"2026-03-04T12:05:00Z","life":0,"seq":42,"structureDigest":"a2d4fd9e7d57bc30546d782ebeeffb16fe1bcbdf5ca6f2176db95c892f911823","presentationDigest":"d7761489950b98e5e7db3c74d98315cce68ea1e96fb94fea355fb39fb935b4e6","whole":true,"more":false,"seed":"4be1c0a2","mark":"9f1c40ab.0.0.0.0","changes":[{"seq":42,"at":"2026-03-04T12:05:00Z","key":"host.power","value":"off"}],"runValidity":{}}
```

An answer has at most 4096 changes, and never ends inside an instant: of what changed at one `at` it has all that has
changed so far, or nothing. Where `more` is true, there are later changes that it had no room for, though it may have fewer
than 4096: ask again at once, as you are behind the machine until `more` is false. Where more than 4096 changes are left of
the next instant alone, the answer has none of them, and `whole` is false.

`runValidity` has what has gone wrong in the node's run so far, so that a program that follows the machine need not read
`status` for it: `failures`, `scheduleFailed` and `solCharactersLost`, each as in `status`, and left out where it has nothing.

#### Wait for a change

With `wait`, a length of time up to `1m`, a call that has nothing to tell is held, so that a program need not ask again and
again:

```
$ curl -s -H "$AUTH" "$O/machine/changes?after=42&wait=30s&mark=9f1c40ab.0.0.0.0"
```

It is answered as soon as there is a change after `after`, `runValidity` is another, a restore is done, a new life of the
machine begins or the node stops, and otherwise once the time is over. The answer is the one that the call without `wait` would
have then, so it may have no change. A call whose answer would not be whole, or has `more`, is not held. The wait is in real
time: the node's clock may stand or run fast.

A failure can come between two calls, and a new life, or another run of the node, that numbers its changes just as far. Every
answer has a `mark`, which differs whenever the run, the life or `runValidity` does. Give the one of the last answer as
`mark`: the wait then ends at once where the node's is another. The text says nothing else; without `mark`, only what happens
during the call ends it.

A node holds 32 such calls at once, half of its connections. One more is answered with 503 and `{"reason":"busy"}`, and its
connection is closed. A node of a tyto that cannot wait answers at once and has no `runValidity` here.

A key that the machine no longer holds has `"gone": true`. [The keys and their values][roost: keys.md] are roost's, and
hold as its format does. Read `machine` again where `whole` is false, and go on from its `seq`: the node no longer
has every change since then, or cannot give an instant in one answer. Do so too where `life` is not the one you read it in:
events are numbered within a life, which a move to another level or a restart after a crash ends. And do so where `seed` is
not the one you had: the node was started anew, and counts its lives and its events from the start. A node given a
`--seed` has the same one in every run, so leave the flag out where you need to tell.

A signal with [limits][roost: roost.md#limits] has the number of each at `q:gpu1.temp0.upper-critical`, and the key
`l:gpu1.temp0.upper-critical` while it is past that one. What passes a limit, a hold, a tick or a value given from outside, gives
the key in the same instant, with the instant and the reading that passed it, and a higher one after it changes nothing. The key goes once the
reading is back by more than the hysteresis: that change alone has `"gone": true` and a `value`, the reading that is back, but none
where the signal reads nothing any more, as with its part pulled. Try it with `machine-hold` and `machine-release`, or freeze
the signal past its limit.

Some firmware does not notice that a hot part was pulled. Where the hardware file names its signals in
[`keptReadings`][roost: roost.md#hardwareyaml], they keep their reading, the limits that it is past and the health that this gives
until the part is there again or the AC is lost, and a hold given meanwhile shows only then.

- **A signal may go by it**, as a GPU that draws less while it is too hot. It does so from the next second on.
- **A limit may turn a computer off**, at the end of the second in which it is passed, whatever guards its power-off. It then
  stays off once the reading is back, and one that is turned on before is off again a second later.
- **Where an [alarm](#alarms) gives a part a health**, `gpu1.condition` is what `machine-condition` set, `gpu1.health` is the worst of
  that and what the alarms give, and `gpu1.health-rollup` the worst of it and the parts that it carries, as
  `host.health-rollup` is for the parts of a computer and `node.health-rollup` for all. A part that is out counts in none.

A capture may show a health that the limits and alarms do not give, and starts all the same. One that is worse stands as a cause of its own:
it is the `condition` of a part or a computer, which `machine-condition` can end, while a rollup or the sensor of a signal with
limits is never better than it as long as the node runs. In place of one that is better, the node serves what they give. The
status lists each such health among the [divergences](serve.md#read-the-runs-validity) as `captured-health`, with the row that
shows it and the alarm. One that alarms which are off would give is no cause of its own: the node serves the health without it, and the
status says so. A sensor that is shown past a limit with a reading that is back by less than the hysteresis is no
difference: the node starts past that limit.

These are rules that the hardware file states. Alone they are no model of heat: nothing cools because a GPU draws less. A
platform whose hardware file has a block `physics` has such a model, as the next section says.

#### A machine that heats itself

Where the platform has physics, a machine works out what its parts draw, how fast its fans turn, how much air and coolant passes
and how warm each part gets, and the signals that the block names read that. Each second of the node's clock is one step, whether
anybody reads or not, so ten minutes come to the same by `clock-advance` as by waiting.
A block `physics` that names no signal is for a simulator of the site: the machine passes over it and does as it would without one.

The test roost's platform `gpu-node` is a server that does so, with a layout and numbers that are made up. Its scenario
`heat-throttle` gives the GPUs work by `machine-inputs` of `gpu1.load` and the like, warms the air at `chassis.inlet` so that
the fans turn faster, takes `fan1` out and lets hot air to the inlet, until a GPU passes its limit and draws less. `heat-coolant`
lets the coolant of the platform `liquid-tray` fall away. Both
run as [run-scenarios.md](run-scenarios.md) says, and are a place to start from.

- **It starts with the readings of the capture**, and they stand until something that the physics go by changes: a load, an inlet, a
  part, the power. Noise that a signal draws for itself is no such change. From then on the temperatures go on from those captured,
  and the watts, the flows and the speeds are what the model comes to. What no capture shows starts as it is at rest.
  A capture of a machine at work shows no load, so its parts fall idle then: have each load of the hardware file start `from` what
  gives the captured watts, which `tyto roost check` names.
- **What a second goes by is what the one before left**: a load that you give shows in the watts two ticks later at the most, and a
  cap that a limit sets, or a fan's speed, does from the next second on.
- **A flow that nobody gave is the fans' affair.** Once `machine-input` has given the air or a coolant a flow, that one passes,
  and it stays given, over a snapshot too, until a `machine-input` of the signal without a `value` takes it back. To clog an
  inlet, give a low flow. A coolant that nothing in the machine moves passes what its signal starts at.
- **Fans go by a curve where the hardware file has one**, as [`table`][roost: roost.md#curves] of the hottest GPU on `gpu-node`:
  they speed up as it warms, draw more by the cube of their speed, and come to rest with it within some minutes. They wait until it
  is 2 degrees cooler before they slow down. While a part that they go by is out, or its sensor has no reading, they turn as fast
  as they can. Hold the sensor at a low number instead and you have one that lies: the fans believe it, and the part gets hot.
- **A fan that no signal tells a speed goes by its curve**, [of the `physics` block][roost: roost.md#the-curve-of-a-mover] or
  the default one, as on `liquid-tray`: by what the sensor at the inlet shows and by the temperatures of the parts, up and down
  no faster than the curve says. It starts at the speed at which it and the parts rest.
- **A part with a `die` in the block shows the temperature of the die**, which follows a load within seconds, while the sink
  behind it takes minutes. Without one the sensor jumps by what the draw does over `within`.
- **A server takes a cap from outside** where its hardware file has an input for it, `chassis.gpu-cap` on `gpu-node`: what each of its
  GPUs may draw, in W. A GPU obeys the lesser of that and what its own limit leaves it when it is hot. `machine-input` of the signal
  without a `value` lifts it.
- **A sink or a cold plate gets fouled** by `machine-input` of the signal that the hardware file names for it, `gpu1.foul` on
  `gpu-node` and `liquid-tray`. The number multiplies what keeps the heat in the part: 1 is clean, 2 is twice that, and less than 1 is
  clean too.
- **A signal that you hold reads what you hold it at**, for the limits too, and the metal goes on beneath. Let go, it reads what the
  part has come to. A cap, a speed or an inlet that you hold does act on the metal. A freeze is such a hold: `chassis.airflow` frozen
  while nobody has given it a flow is held at the 0 that it reads, and no air passes. An offset of it does nothing until it is given
  one.
- **What the metal goes by is held to what makes sense, and the signal reads on as given**: a load, a speed or how far a coolant is
  open to 0 to 1, a `foul` to 1 at the least, a cap to 0 W at the least, and a temperature to -273.15 to 1000 C. So a load given in
  percent is all of the load. `roost check` tells of a number in the hardware file that is probably in the wrong unit.
- **A fan or a supply is out** when it is removed or its `machine-condition` is `critical`. A health that a limit gives it ends
  nothing. A fan that hangs on that supply alone, by `power.graph` of the hardware file, or sits in it, by its `board`, stands
  until the supply is mended or replaced.
- **What comes of missing supplies is for limits of the hardware file**: those left share the draw, whatever they are rated for. On
  `gpu-node` one over its rating makes the health of the host `Warning`, and with none left the host goes off. The BMC answers on,
  as only the feeds can take its power.
- **A limit that lowers a cap does so while it stands**, and the part draws all again two seconds after it is over. A sensor reads less
  as soon as its part draws less, so how long a hot part stays throttled, and how often it is again, goes by the hysteresis of the
  limit, which is the hardware file's. A GPU of `gpu-node` with a clean sink stays throttled until its air is cooler; with a sink
  fouled by 1.5 or more and the right air it is throttled again and again, a minute or so apart, with an entry in the log each time.
- **Without AC** the fans stand and the parts cool, with their sensors unread. A reset of a controller, a level move and a restore
  leave every part as warm as it was, and every fan on a curve at its speed. A part that was removed comes back as warm as the air at the inlet, and so does a new one that
  `machine-replace` puts in its place. One that is only seated again keeps its heat.
  A new part is clean, whatever its `foul` was given.
- **A machine that is off tells what crosses its edge**: `machine` and its changes go on giving what the device, its coolant and its
  feeds tell, such as `chassis.draw`, `chassis.exhaust` and the heat into each coolant. That is 0 W drawn without AC. With AC and the
  host off it is what the hardware file has the parts, fans and supplies draw that do not hang on the host, 0 W where it has none.
  What is warm gives its heat away until it is as cool as what passes it. Over Redfish and IPMI a sensor without power shows what the
  platform has it show, and every other signal without power has a `validity` here.
- **The status says what is made up**: numbers of the block that nobody measured or published are listed as `physics of the parts`
  and the like, `provisional`, and seconds that ended with temperatures for which the equations are not meant are counted by the
  divergence `physics-out-of-range`.

A computer that the hardware file has run only while something holds, such as a card in one of its modes, has `host.halted`
where that kept it from starting: the key that did, as `card.mode.active`. It has power and runs nothing until a reset or a
power cycle finds that it holds. `host.halted` is `install` while an image is being installed on the computer. Other words may
come there, for other causes. A choice of a part is at `card.mode.active`,
what is staged at `card.mode.pending`, and how many of its resets have gone by at `card.mode.passed`.

### Read the structure of the machine

`machine/structure` answers what the machine is made of, for a tool that has no files of the roost: its computers and
controllers, each of these with the `component` that it is, each part with its kind, the `board` that carries it, the `parent`
whose events reach it, its firmware and its choices with their values, the links with their lanes, the sources of power and what
each feeds, and the signals, with the `kind` of each that has one, as `temperature`, and those that are an `input`. It does not say which feed is lost, nor does
the state, where a part without power may have lost it for another reason: whoever switches the feeds has to remember which
are out. Beside it is what `machine` answers, `state` and all, at the same instant, so a tool reads this once and follows the
changes from its `seq`. Here at `tyto serve --roost testing/roost --platform riser`, a link that loses lanes:

```
$ curl -s -H "$AUTH" $O/machine/structure | jq -c '.structure.components[1], .structure.links[0], (.state[] | select(.key == "card1.link-width"))'
{"component":"card1","kind":"card","board":"riser"}
{"component":"card1","width":16}
{"key":"card1.link-width","value":"16"}
$ curl -s -H "$AUTH" $O/machine/presentation | jq -c '.redfish[] | select(.key == "card1.link-width")'
{"controller":"bmc","path":"/redfish/v1/Chassis/1/PCIeDevices/Card1","pointer":"/PCIeInterface/LanesInUse","key":"card1.link-width","owner":"card1"}
$ curl -s -H "$AUTH" -d '{"component": "card1", "width": 4}' $O/machine/link
$ curl -s -H "$AUTH" "$O/machine/changes?after=0" | jq -c '.structureDigest[:8], (.changes[] | select(.key == "card1.link-width"))'
"a2d4fd9e"
{"seq":4,"at":"2026-12-27T02:06:24.813852233Z","key":"card1.link-width","value":"4"}
```

Three things are kept apart:

- **The structure** is the physical machine, and the same for every machine of the kind. No act, fault, choice or firmware changes
  it, and a part that is out is still in it. `structureDigest` is its digest: two nodes with the same one have the same structure,
  so one copy serves for both. Only another `hardware.yaml` or `topology.yaml` gives another.
- **The state** is that of this machine. A part that is out has `f:<part>.absent`, a link its lanes at `<part>.link-width`, a
  computer without power `off`. `machine` answers it alone, with both digests.
- **The presentation** is how the machine is shown, which its firmware can change. `presentationDigest` is its digest. Where
  firmware takes effect that the platform has a bundle for, the node moves to that bundle: `machine/changes` has another `life`,
  and another `presentationDigest` where the bundle shows the machine in another way. Read `machine/presentation` again when
  that digest is not the one you had. An image that is only staged changes nothing.

The numbers of the hardware are this machine's own, and [neither digest](#what-is-not-as-it-was-at-first) tells of them.

A node makes both for each answer and holds neither. A program that follows many nodes holds one structure for all with its digest.

`machine/presentation` lists the PCI functions with every part in and working, each with its `parent` bridge and what is `behind`
it; what is out or has no link the state tells. To go from a request of a client to a part, look up its path in `redfish`: a row
has the property, the key it shows and the `owner` of the key. A place that shows several keys has a row for each: a part's presence
has `f:<part>.absent` and `f:<part>.dark`, and a staged value the active one too. A row has no `owner` where the key is a reading
that the platform names only by its place, as `q:/redfish/v1/Chassis#/Status/State`. A path with no row shows nothing of the
machine by the platform's rows. The boot request, the virtual media, a computer's settings and its network links are shown too and
have no row here, nor has anything of a controller that runs from its firmware image, as only the firmware knows what it shows.

### What is not as it was at first

`machine/presentation` has every number that [`machine/identity`](#change-the-numbers-of-the-hardware) can change, from the start
on and each once, however many resources show it. This ran against
`tyto serve --roost testing/roost --platform relay --bundle b1 --seed 5eed`:

```
$ curl -s -H "$AUTH" $O/machine/presentation | jq -c '.baseline, (.numbers[] | select(.owner == "bmc" and .name == "serial"))'
{"frozen":false,"replaced":[]}
{"name":"serial","owner":"bmc","ownerKind":"controller","value":"SYN-BMC-0001","baseline":"SYN-BMC-0001","keys":["q:/redfish/v1/Managers/1#/SerialNumber"],"places":[{"path":"/redfish/v1/Managers/1","pointer":"/SerialNumber","name":"serial"}]}
```

- **`owner`** is the part that has the number, else the controller that [brings it](#replace-the-bmc), else the computer whose
  system shows it, else `node`, the machine. `ownerKind` says which, as a controller and the part that it is may have one
  name. A number that no row of the platform gives a part is not told as the part's, though its resource may be that of the
  part.
- **`value`** is the number that the machine has. What a client wrote over it at a place shows there alone.
- **`baseline`** is the number that the hardware [started with](#set-the-numbers-up-before-the-first-boot), and `replaced`
  says that the part or the controller came in place of the first one. The `baseline` of the machine says whether it is
  `frozen`, so that a change no longer sets it up, and lists the parts `replaced`, those without a number too.
- **`waiting`** is a number that an emulated controller has only from its next start, as in `machine/identity`.
- **`keys`** are those that `machine/changes` tells the number by. The numbers are as of `seq`, so follow the changes from
  there. A row of `q:node.baseline` among them says that the baseline [was settled or taken
  anew](#set-the-numbers-up-before-the-first-boot), and what it is then: nobody has to read the presentation again for that.
  After a `restore` read it again, as the baseline is the snapshot's: the changes have a row of the key where that is another.
- **No digest tells of a number**, nor of a controller that is another or out: nobody has to read the structure again for one.

The first read of the numbers looks through the whole capture, once for all nodes that serve it: 0.2 s for one of 10,000
resources. What it finds is kept. Neither `machine`, with its digests, nor `machine/structure` looks.

In [GraphQL](#ask-in-graphql) `numbers(changed: true)` is what is not as it was at first. Here the numbers are settled, the BMC is
replaced, and an accelerator is given another serial number:

```
$ curl -s -H "$AUTH" -d '{}' $O/machine/baseline
$ curl -s -H "$AUTH" -d '{"component": "bmc"}' $O/machine/replace
$ curl -s -H "$AUTH" -X PATCH -d '{"parts": {"accel1": {"serial": "RELAY-ACC-0002"}}}' $O/machine/identity
{"parts":{"accel1":{"serial":"RELAY-ACC-0002"}}}
$ ask '{machine {baselineFrozen numbers(changed: true) {name value baseline replaced
      owner {... on Component {component} ... on Controller {controller} ... on Computer {computer}}}}}' |
    jq -c '.data.machine | .baselineFrozen, .numbers[]'
true
{"name":"serial","value":"RBD-QBR-7064","baseline":"SYN-BMC-0001","replaced":true,"owner":{"controller":"bmc"}}
{"name":"uuid","value":"5a5a5a5a-2951-4f79-ab8f-52c650ebdc06","baseline":"00000000-0000-4000-8000-0000000000b1","replaced":true,"owner":{"controller":"bmc"}}
{"name":"serial","value":"RELAY-ACC-0002","baseline":"RELAY-ACC-0001","replaced":false,"owner":{"component":"accel1"}}
$ ask '{machine {controller(name: "bmc") {component {component replaced state(keys: ["f:bmc.absent"]) {key}}}}}' | jq -c .data.machine
{"controller":{"component":{"component":"bmc","replaced":true,"state":[]}}}
```

A BMC that is out has `f:bmc.absent` there. Once `machine-baseline` takes the present numbers as the first, nothing differs:

```
$ curl -s -H "$AUTH" -d '{"again": true}' $O/machine/baseline
$ ask '{machine {numbers(changed: true) {name}}}' | jq -c .data
{"machine":{"numbers":[]}}
```

### Ask in GraphQL

`POST graphql` answers a question in [GraphQL](https://graphql.org) about the one machine of the node: what `machine`,
`machine/structure` and `machine/presentation` answer, joined and cut to what you ask for, in the same words.
[The schema](../reference/schema.graphql) lists it all. Every field that leads to another part has one that leads back. A
question only reads: acts are the calls above. These ran at `tyto serve --roost testing/roost --platform riser`, first the
temperatures, each with the part it is of and where Redfish shows it:

```
$ ask() { jq -n --arg q "$1" '{query: $q}' | curl -s -H "$AUTH" -d @- $O/graphql; }
$ ask '{machine {signals(kind: "temperature") {signal owner {... on Component {component kind}}
      state {value validity} redfish {path pointer}}}}' | jq -c '.data.machine.signals[], .extensions'
{"signal":"accel1.temp0","owner":{"component":"accel1","kind":"gpu"},"state":[{"value":"41.0","validity":null}],"redfish":[{"path":"/redfish/v1/Chassis/1/Thermal","pointer":"/Temperatures/0/ReadingCelsius"}]}
{"signal":"chassis.inlet0","owner":{"component":"chassis","kind":"chassis"},"state":[{"value":"24.5","validity":null}],"redfish":[{"path":"/redfish/v1/Chassis/1/Thermal","pointer":"/Temperatures/1/ReadingCelsius"}]}
{"life":0,"seq":0,"now":"2026-12-27T14:10:21.757712564Z"}
```

Then what a riser takes with it, once it is out:

```
$ curl -s -H "$AUTH" -d '{"component": "riser"}' $O/machine/remove
$ ask '{machine {component(name: "riser") {carries {component link {width} state(keys: ["f:card1.absent"]) {key value}}}}}' | jq -c .
{"data":{"machine":{"component":{"carries":[{"component":"card1","link":{"width":16},"state":[{"key":"f:card1.absent","value":"riser"}]},{"component":"card2","link":{"width":1},"state":[]}]}}},"extensions":{"life":0,"seq":5,"now":"2026-12-27T14:10:21.768637336Z"}}
```

An alarm has the parts that it waits for, and each part of the machine, each computer and each signal has under `alarms` what waits
for a key of its own, or worsens its health. A signal's own limits are there too. From there it goes on to what Redfish shows of it. This ran at
`tyto serve --roost testing/roost --platform limits`, with one GPU too hot:

```
$ curl -s -H "$AUTH" -d '{"signal": "gpu1.temp0", "value": "95"}' $O/machine/hold
$ ask '{machine {component(name: "gpu1") {alarms(standing: true) {alarm {name health} since value signal {signal}
      log {path severity message}}}}}' | jq -c '.data.machine.component.alarms[]'
{"alarm":{"name":"gpu-hot","health":"critical"},"since":"2026-12-31T15:32:00.017280998Z","value":"95","signal":{"signal":"gpu1.temp0"},"log":[{"path":"/redfish/v1/Systems/1/LogServices/Events/Entries/1","severity":"Critical","message":"Sensor 'gpu1.temp0' reading of 95 (Cel) is above the 90 upper critical threshold."},{"path":"/redfish/v1/Managers/1/LogServices/Own/Entries/1","severity":"Critical","message":"GPU1 is too hot. Reading=95.000000 Threshold=90.000000."}]}
{"alarm":{"name":"gpu1.temp0.upper-critical","health":null},"since":"2026-12-31T15:32:00.017280998Z","value":"95","signal":{"signal":"gpu1.temp0"},"log":[]}
```

- **State** is asked for by key, at the machine or at what owns the keys: `state(keys: ["host.power"])`, or all of it without
  `keys`. A key that the machine does not hold, or that is another owner's, is left out of the list. The `width` of a link is that
  of the structure; what it runs at is in the state, at `<part>.link-width`.
- **One answer is of one instant**, the one in `extensions`. Follow the changes from its `seq`, as from that of `machine`.
- **Alarms** are at `alarms`, and one at `alarm(name:)`. `standing: true` leaves those that stand. Each of its `parts` has the
  `key`, what it `worsens` the health of, whether it `stands` and `since` when, or the instant at which it is `due`, its `redfish`, the properties that the alarm sets,
  and its `log`, the entries that the logs still hold. An entry that a log dropped is not there, and neither is any of a BMC that
  runs from its firmware image.
- **The limits**: 16 operations and fragments in all, fields within fields at most 16 deep, and 30000 parts, keys and places,
  each counted as often as the question comes by it. Fields under many other names make each count for more. `components`,
  `signals`, `redfish`, `ipmi`, `numbers` and `alarms` count all that they look through, whatever `kind`, `path`, `keys`, `changed`
  or `standing` leave. A question past a limit is refused whole, never answered in part.
- **A refusal** has `errors` with a message for people beside the `reason`, whatever its status:
  `{"reason":"too-deep","errors":[{"message":"..."}]}`. The type is `application/json`, or `application/graphql-response+json`
  for a client that accepts it and does not prefer the first.

The node makes what a question needs and drops it with the answer. `--graphql=false` turns the call off, which then answers 404
with `graphql-off`; a replay does not have it.

### Install an image on a computer

Some computers, such as the one of a card, are installed by an image that is written to them from outside. Where the hardware
file says so with [`install`][roost: roost.md#hardwareyaml], this is how one arrives, here at
`tyto serve --roost testing/roost --platform card`:

```
$ curl -s -H "$AUTH" -d '{"computer": "host", "images": [{"component": "disk", "firmware": "os", "version": "3.0"},
      {"component": "card", "firmware": "nic", "version": "41.0"}]}' $O/machine/install
```

The computer resets, or starts if it is off, as by any reset or start: its guards and the power constraints may refuse it, and it
counts for a choice that waits for one. In place of a boot it then runs the install, for the time that the hardware file states:
its boot progress is the state stated there, `host.halted` is `install`, and nothing else runs on it. At the end every version is
written at once and the computer resets again, which no guard keeps, and boots. A version that waits for a reset, such as that of
the card here, is `pending` until it comes. The changes show it all: each version at `disk.os.applying` from the arrival on, then
at `disk.os.active`, or at `card.nic.pending`.

A power-off, a reset or a loss of AC cuts the install, from the arrival on, and leaves each firmware as its `interrupted` rule
says. Where that leaves the part that the image is for in recovery, the computer boots to its `noBoot` state until an image is
installed: a part that is replaced is still in recovery. Where it leaves the part dark, no image is taken for it until a
`machine-replace`, which alone lets the computer boot, as the part keeps the version it had. The reset of a controller cuts
nothing. A mode of a part that keeps the computer from running keeps no image from being installed: the reset that ends the install
halts the computer again if the mode is still in effect. An image that arrives takes the place of what waited in the slots it
sets, as a flash's does. A snapshot holds an install, and a restore goes on with it.

The versions are all that is installed: no disk image is written, so a host in a
[virtual machine](host-vm.md) or a [program](host-program.md) is stopped for the install, and afterwards starts from the disk or
the program that it had.

A client sends such an image through the update service of a controller that has the `firmware-update` capability and powers the
computer: an image that sets a version of the part that `install` names is installed so, in place of a flash. The run is in
`apply` while the computer installs it, and the controller is busy, whether the set states `phases` or not. The machine refuses
the image for the reasons that `machine-install` is refused for, and the run is then `refused`.
[Firmware updates](#firmware-updates) says what the task shows.

### Give a signal a value from outside

Some values are not the node's to decide: what a power shelf puts out follows from every load on its bus. The hardware
file gives such a signal [`input`][roost: roost.md#hardwareyaml], and whoever knows the value sets it. The `card`
platform has one, which says whether the other end asserts a line:

```
$ curl -s -H "$AUTH" -d '{"signal": "card.asserted", "value": "1"}' $O/machine/input
```

The signal, and what reads it, show the value from the next tick. The signal keeps every decimal you gave; what reads it is
written in its own decimals, which it takes from the signal's `from`: write `from: 2500.0` where a reader should keep one.
This is no fault, and none is listed: a fault stands over it. A hold or a freeze of the signal wins until its release, which
shows the value given last, and an offset is added to it; a value that with the offset would drive the signal past the
largest number it can be written as is refused 400, as such an offset is. The value is the outside world's, so it outlasts a
loss of AC, a power cycle, a controller's reset, a move to another level, and a reseat or a replacement of the part; while
the part is out or without power the signal cannot be read, as any other. The act without a `value` takes back the
one that was given, and the signal reads its `from` again from the next tick. A snapshot holds the value, and a restore gives
the one saved, or none where none was. `machine` lists it at `i:<signal>` as you wrote it, once one was given and until it is
taken back, so `310.50` after `310.5` is a change, and the signal is then written
in two decimals. Scheduled, the act changes the value at an instant to come.

### A plant drives the machine

A program that simulates a hall, a plant, can give a machine its air, coolant and power itself. The plant of updraft does so
with `updraft serve --link`. The operator listener serves its three calls below `/v0/edge`, not below `/admin/v1/`, with the
operator's address, token and TLS: `GET /v0/edge` says what the machine is and who drives it, `POST /v0/edge/step` gives it
what it is given and answers what it does, and `POST /v0/edge/leave` lets go. Their bodies and refusals are in updraft's
[reference of the edge API](https://github.com/sineferro/updraft/blob/main/docs/reference/edge-api.json). The token that may
only read may read the edge, and not drive.

To try it, take the example `gpu` of updraft: a room with one rack of four servers of the platform `gpu-server`, which tyto
serves. With `updraft` and `tyto` installed, in a new directory, one terminal runs the servers:

    roost=$HOME/updraft/examples/roost    # examples/roost of your checkout of updraft
    tyto serve --roost $roost --platform gpu-server --count 4 --deployment-id lab --addr 127.0.0.1:10443 \
        --admin-addr 127.0.0.1:9443 --admin-token-file lab.token

A second one, with `roost` set in the same way, runs the plant:

    updraft serve --roost $roost gpu --listen 127.0.0.1:9600 --token-file plant.token \
        --link 'r1/n{1..4}=http://127.0.0.1:{9443..9446}' --link-token-file lab.token

And a third one asks the first server who drives it, tries to set its inlet, which is refused with `linked`, and reads from the
plant what the server draws:

    node() { curl -s -H "Authorization: Bearer $(cat lab.token)" http://127.0.0.1:9443/"$@"; echo; }
    node v0/edge
    node admin/v1/machine/input -d '{"signal":"chassis.inlet","value":"20"}'
    curl -s -H "Authorization: Bearer $(cat plant.token)" http://127.0.0.1:9600/v0/plant | jq -c '.told["r1/n1"]'

[Machines in other programs](https://github.com/sineferro/updraft/blob/main/docs/guides/links.md) of updraft goes on from
here: load that warms the hall, a lost air handler, and the server's cords switched off on two PDUs.

A machine can be driven where the `physics` block of its hardware file tells what a plant has to know: its draw, the heat
that leaves with its air, and of each coolant its heat and what it lets pass. Any other, and a node that replays a capture,
answers 409 `no-edge`.

- **What a step gives** goes in by the inputs that the block names, as `machine-inputs` does. An input is set again only where
  it moved by more than 0.2 C, or a flow by more than 1 %, from what the machine has. A flow that the plant no longer tells
  is taken back. A step that says what the machine has writes nothing.
- **A dark cord is a lost feed**, as `machine-ac-loss`, and it comes back with the cord. Where the supplies of a machine do
  not tell its feeds apart, it has one cord with no name, and that stands for all of them.
- **The answer** is what the signals read at the last tick, those without power too: what each cord draws, the heat into the
  air and into each coolant, and how fast the fans turn. A dark cord draws nothing. The machine takes no cap from a plant.
- **The plant's scale is the node's.** 0 holds its clock. A node whose computer runs in a virtual machine, or whose BMC runs
  in an emulator, keeps its own and says `setsScale: false`.
- **One driver at a time.** While there is one, `machine-input` and `machine-inputs` of what it gives, `machine-ac-loss` and
  `machine-ac-restore` of its cords, and `clock-scale` are refused 409 `linked`: act on the plant. A hold, a fault and all else
  stay yours. So a second program that would drive the same facts is refused too.
- **A driver that leaves, or is not heard for 10 s of real time,** leaves the machine with what it was told last, and you
  may say it again.
- **A snapshot has no link.** A restore gives the machine what the snapshot holds, and the next step of the plant gives it
  what the plant says again.

### Change a limit

A [limit][roost: roost.md#limits] has two numbers, which are one until somebody changes it: the metal's, which the hardware file or the
capture has, and the controller's threshold. A signal with none there whose IPMI record compares it with thresholds has those as its
limits, and the record's numbers are the metal's. `limits-set` changes the threshold. These ran at
`tyto serve --roost testing/roost --platform limits`:

```
$ curl -s -H "$AUTH" -d '{"signal": "gpu1.temp0", "value": "88"}' $O/machine/hold
$ curl -s -H "$AUTH" -d '{"signal": "gpu1.temp0", "limit": "upper-critical", "number": "85"}' $O/limits/set
$ curl -s -H "$AUTH" $O/alarms/gpu1.temp0.upper-critical
{"name":"gpu1.temp0.upper-critical","when":{"past":"gpu1.temp0.upper-critical"},"enabled":true,"of":"sensor",
 "limit":{"number":"85","hysteresis":"3","metal":"90"},"changed":true,
 "parts":[{"key":"l:gpu1.temp0.upper-critical","owner":"gpu1","stands":true,"since":"...","value":"88"}]}
$ curl -s -H "$AUTH" -d '{"signal": "gpu1.temp0"}' $O/limits/clear
```

- **What is told goes by the threshold**: the health of the sensor, its state over IPMI, the alarms that wait for the limit, and
  the numbers that Redfish and IPMI show. The reading is judged at once, with entries as for any that passes a limit.
- **What the limit does goes by the metal's number**: a throttle by `past(...)` and a protection by `turnsOff`. So no threshold
  turns a protection off, and none takes the power.
- **A client changes it too**, by a `PATCH` of `Thresholds` of a `Sensor` whose `Allow` has that, or of the older members of `Thermal`
  and `Power`. The capture has to show the threshold, and the controller set has to name some capability. `null` takes a threshold out
  until it is set again. `Sensor.ResetThresholdsToDefaults` gives the first numbers back where the capture has the action.
- **The limits stay in order**: a caution past a critical one is refused, and so is a limit that the signal does not have.
- **A number is one that the sensor can tell**: what its IPMI record cannot hold is refused, but for the number that the metal has,
  and so is a changed hysteresis that no reading would be back by. A signal with no such record has a limit above zero over at zero
  at the latest. Whatever form a number is given in, `085.50` say, each surface shows it as `85.5`.
- **A hysteresis has a side**: a client may leave out its sign, and a changed one is shown below zero for the upper limits and above
  for the lower ones, as DMTF's schema has it. It is a number always: `null` for one is refused, and 0 is none.
- **It is kept** over a reset of the controller and a loss of AC, in a snapshot, and at another level that has the limit. A factory
  reset gives the first numbers back. With `thresholds: {volatile: true}` in the hardware file a reset and a loss of AC do too. They
  are the BMC's: a reset of another controller changes none.
- **A reset that gives numbers back is not logged by itself**: what they change while the controller is down is as anything that
  happens then, so a log's last word may be of an alarm that is over, or miss one that stands. Only a `log` with `standing: true`
  tells again what stands once the controller is up.

### Set an alarm

`GET alarms` lists what the machine tells of itself and when, and `alarms/<name>` gives one alarm. These ran at
`tyto serve --roost testing/roost --platform limits`, whose GPUs are critical past 90 degrees:

```
$ curl -s -H "$AUTH" $O/alarms/gpu-hot
{"name":"gpu-hot","when":{"past":"gpu{i}.temp0.upper-critical"},"health":{"of":"gpu{i}","is":"critical"},
 "log":[{"in":"events"},{"in":"own","entry":"hot","clear":"cool","standing":true}],"enabled":true,"of":"platform",
 "parts":[{"key":"l:gpu1.temp0.upper-critical","owner":"gpu1","stands":false,"worsens":"gpu1"},
          {"key":"l:gpu2.temp0.upper-critical","owner":"gpu2","stands":false,"worsens":"gpu2"}]}
```

`health` is as the alarm was written, with its holes. Each of the `parts` says at `worsens` whose health is worse while the alarm
stands by that key.

**A [limit][roost: roost.md#limits] is the alarm that a sensor declares**, and is in the list under its own name, with the number and
the hysteresis that the reading is held to:

```
$ curl -s -H "$AUTH" $O/alarms/gpu1.temp0.upper-critical
{"name":"gpu1.temp0.upper-critical","when":{"past":"gpu1.temp0.upper-critical"},"enabled":true,"of":"sensor",
 "limit":{"number":"90","hysteresis":"3"},"parts":[{"key":"l:gpu1.temp0.upper-critical","owner":"gpu1","stands":false}]}
```

It is always on, also with `--alarms=off`: the sensor shows by it that it is past a threshold, in its health and over IPMI. `alarms` in
the hardware file are what is told beyond that, by the health of a part, by logs and by properties. A sensor with no limit shows
no health of its own, and neither does one whose limits are a record's: they show over IPMI and in this list.
`alarms-set`, `alarms-clear` and `alarms-enable` refuse a limit, whose number [other acts change](#change-a-limit), and
`{"all": true}` leaves it as it is.

`alarms-set` takes the same form as the other alarms, which is that of the [hardware file][roost: roost.md#alarms]. This one makes a GPU `Warning` once
it has been too hot for 30 seconds, in place of the platform's own:

```
$ curl -s -H "$AUTH" -d '{"name": "gpu-long-hot", "when": {"past": "gpu{i}.temp0.upper-critical"},
    "for": "30s", "health": {"of": "gpu{i}", "is": "warning"}, "log": [{"in": "own", "entry": "hot"}]}' $O/alarms/set
$ curl -s -H "$AUTH" -d '{"name": "gpu-hot", "enabled": false}' $O/alarms/enable
$ curl -s -H "$AUTH" -d '{"signal": "gpu1.temp0", "value": "95"}' $O/machine/hold
$ curl -s -H "$AUTH" -d '{"by": "30s"}' $O/clock/advance
{"now":"2026-12-31T14:59:19.920924874Z","scale":1}
$ curl -s -H "$AUTH" $O/alarms/gpu-long-hot
{"name":"gpu-long-hot", ... "enabled":true,"of":"operator",
 "parts":[{"key":"l:gpu1.temp0.upper-critical","owner":"gpu1","stands":true,"since":"2026-12-31T14:59:19.913366721Z","value":"95","worsens":"gpu1"},
          {"key":"l:gpu2.temp0.upper-critical","owner":"gpu2","stands":false,"worsens":"gpu2"}]}
```

- **While the cause has not lasted long enough**, the part has the instant at which the alarm will stand as `due`. That is by the
  node's clock, so on a clock that stands still it waits. One advance of 30 seconds and thirty of one come to the same.
- **One that is set while its cause is there** acts at once, or after its `for`. The same alarm set again changes nothing, and one that
  waits waits on.
- **One of the platform's** can be changed, by setting another of its name, or turned off, and `alarms-clear` gives it back as it was.
  It cannot be deleted.
- **A name** is of letters, digits, `_` and `-`. `set`, `clear` and `enable` are refused, as those are the acts beside `alarms/<name>`.
- **Turned off, an alarm tells nothing**: no health, no entry, no event, no record over IPMI and no property. Turned off while it
  stands, what it gave goes back, the `kept-health` of a part too, and no log says that it is over. `{"all": true, "enabled": false}` does so to every alarm the machine
  has, and `tyto serve --alarms=off` starts a node so. A snapshot does not hold the flag, only the alarms that somebody changed.
  After a restore all others are on or off as the node was started, whatever they were in the node that the snapshot is of, and
  what stood by one that is off is gone.
- **What a limit does to the machine goes on**: a GPU that is too hot draws less, and past a limit that `turnsOff` a computer, that
  goes off. A sensor shows its reading, and the health that its own limits give, as before.
- **A property that an alarm sets** has to be in the capture, with a value of the same type, and nothing else of the platform may show
  something there. It is Redfish's alone. Its path may be written with a slash at the end or without, whichever the capture has.
- **A refusal says where in the alarm it is, and why**: `{"reason":"invalid","at":"/when/past","why":"a limit that no rule gives"}`.

They are acts as all others: a [schedule entry](#schedule-an-act) and a scenario can make them, and a snapshot holds the alarms that
were set, those that stand and those that wait. In a scenario braces are [placeholders](run-scenarios.md), so give a text with a hole
as a value of `with`, as the test roost's `alarm-set` does. The [status](serve.md#read-the-runs-validity) lists each alarm that is
not as the platform has it among its divergences, as `alarm`, and a node started with `--alarms=off` as `alarms-off`. A node whose BMC
runs from its firmware image refuses the three acts with `bmc-emulated-simulated`: that firmware raises alarms of its own.

### Schedule an act

A schedule holds acts ahead of time. `schedule-add` takes the wait, the name of an act and the body that act takes, and the
node makes the act when the wait has run on its clock, as if you had called it then:

```
$ curl -s -H "$AUTH" -d '{"after": "5m", "act": "machine-ac-loss", "body": {"feed": "feed-a"}}' $O/schedule/add
{"id":1,"due":"2026-03-04T12:05:00Z"}
```

To name the instant and not the wait, give `at` in place of `after`: a date and time with its offset from UTC or a `Z`,
as `clock` gives the node's own, on the node clock. So several nodes can be given one act for one moment, however long
it takes to reach them all. An instant that has gone by is due as the add is made, as a wait of `0s` is, and the
answer's `due` shows it; one over 720 hours ahead is a 400, `too-late`, as a wait over 720 hours is.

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

An entry may not be a `clock-advance`, a `schedule-add` or a `schedule-clear`, which would fire inside what fires them, nor,
on a node that runs a host in a virtual machine, a `clock-scale`. An entry that is a `level` makes the move as the same call
from outside does: it waits for the requests under way, and the operator's other acts and advances go on while it waits. But
it ends those that wait on the node clock, which nothing may move while the advance that made it due waits for it: their
connections are closed unanswered, those that a move or restore before it waits for too. The node fires one entry at a time,
so an advance past an entry waiting behind that move waits for the move too, the clock standing at the entry's instant
meanwhile: an advance answers once every entry it brought due has been made. An entry with a wait of `0s` has been made when
its `schedule-add` answers, so a step after it sees what it did; it is made as any entry is, one at a time, so the add waits
for an entry being made before it, and for its own act (a `level` for the requests under way, as the call from outside does).
The most is 256 entries pending, each with the body its act may have from outside, and a wait of none to 720 hours that falls
due within the year 9999; the 256 newest finished entries are kept, and `dropped` counts those given up. The schedule is the
node's, not a life's: a restart after a crash or a move to another level leaves it as it is, a snapshot neither holds it nor
changes it, and a `restore` leaves it alone. A node that is stopped fires nothing, one closed before it serves included.

### Take a snapshot at an instant

`snapshot` is read when its request arrives, and a tool may change the node before that. The act `snapshot-take` takes the
snapshot and the node keeps it, so it can be [scheduled](#schedule-an-act): a program that drives many nodes gives them all
one instant by `at`, and fetches the snapshots when it likes, with no pause of their clocks, whatever tools go on doing.

```
$ curl -s -H "$AUTH" -d '{"after": "10m", "act": "snapshot-take", "body": {"name": "site-7"}}' $O/schedule/add
{"id":2,"due":"2026-03-04T12:10:00Z"}
$ curl -s -H "$AUTH" "$O/snapshot/taken?name=site-7"
{"reason":"not-taken"}
$ curl -s -H "$AUTH" -d '{"by": "10m"}' $O/clock/advance >/dev/null
$ curl -s -H "$AUTH" "$O/snapshot/taken?name=site-7" -o site-7.json
```

It is what `snapshot` would have answered at that instant, in the act's turn: it shows what the entries before it did, and
nothing of those after it. Its `machine.now` is when it was taken, on the node clock. No snapshot holds the schedule, so a node
restored from one does not take another.

The name is yours, of 1 to 64 characters. The node keeps the last snapshot taken and no other, and a fetch leaves it there, so
one that was cut off is asked for again. A fetch by any other name answers 409, `not-taken`, as it does until the act has been
made; so give each snapshot a new name. Where the node refuses a snapshot, the act fails as `snapshot` does, with the same
status and reason, and so does its fetch; the snapshot before it is then gone too.

What is kept is no part of the node's state: no snapshot holds it, and a restore, a move to another bundle and a restart after a
crash leave it as it is. It is gone when the node stops. It bears the secrets that any snapshot does.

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
surface. Those of IPMI match by `netFn` and `command` in place of a method and a path: see
[the IPMI guide](ipmi.md#faults).

On a node whose BMC runs from its firmware image, only the faults of a connection or a datagram work, and the rest are refused
by name: see [what an emulated BMC serves](serve.md#what-an-emulated-bmc-serves).

### Desync: a controller that reports state out of step

A controller whose set has the `desync` capability can answer success to a write or an action and then not do it, or
do it at a later event, as the set's rules say ([capabilities.md][roost: capabilities.md#desync]). The machine keeps
the truth, and the controller reports it unless a rule says it reports the value that was asked. `desync-arm` makes the
next attempt of an effect desync, as the rule for it says, here at `tyto serve --roost testing/roost --platform desync`:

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
connection and resets it, and the node's log says so. A request that waits counts among the connections the service
is open to, so a stuck service can fill its cap. A request met while stuck or crashed uses none of a protocol fault's
count. A reset of the controller, an AC cycle or loss, a restore, a move to another level, the node's own restart after
a panic, and a `machine-replace`, `machine-remove` or `machine-reseat` of the part that the controller is each
end the state, and `surface-set` on a controller whose own image is dark or that is out is a 409, and a held connection
is reset where the service restarted meanwhile. A shutdown, a reset or a move to another level never waits on a held request. `status`
lists each surface with its state, when it began, when it ends of itself and what began it.

The service holds its sessions in memory and saves them as it exits cleanly. So a crash, however it came, ends every
Redfish session, and a login then under way opens none. So does a restart that ends a hang, set over `stuck` or at the end
of its `for`, since a hung process is killed and saves nothing; `up` set over `stuck` lets the same process go on, with
its sessions. `restarting` set on a service that is not stuck is a clean restart and keeps them, idling on the node clock
meanwhile. A reset of the controller ends them too, unless its set has the `reset-keeps-sessions` capability, which names
[the reboots that end them all the same][roost: capabilities.md#reset-keeps-sessions]. Accounts, settings and event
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
`surface-set` with `"surface": "ipmi"`, and neither service's state touches the other. [The IPMI
guide](ipmi.md#a-service-that-hangs-crashes-or-goes-stale) says what a client sees of each state.

### IPMI over LAN

A node whose platform states it answers IPMI over LAN beside Redfish, as a view of the same machine and controller: each act
here shows in both. [The IPMI guide](ipmi.md) says how to start and reach one, what it answers, and what becomes of its
accounts, boot flags, event log and settings over a reset, a move and a restore.

### The controller's clock

Each controller of a node has a clock: the machine's, plus an offset of its own. The machine's is the node's clock plus the
offset of the RTC of the computer that the node's BMC powers: zero until a guest sets its RTC, when the node runs [a host in a
virtual machine](serve.md#run-the-host-in-a-virtual-machine). The offset of its own is zero until a client sets the clock,
which it can only where [IPMI serves the event log](ipmi.md#the-clock-and-ntp). While the controller's NTP is on its clock is
the node's alone, and when NTP is turned off it goes on from there.

Every time that a controller shows is of its clock: the `Date` header, the dates of log entries and the events that tell of
them, the `StartTime` and `EndTime` of a Task, the timestamps of metric reports, the `LastStateTime` of a boot's progress,
IPMI's Get SEL Time, and the place where the set has Redfish show the clock. What is dated already keeps its date, so a Task
under way as the clock is set back may end before it started. The `DateTime` of a LogService runs with the clock, in its
captured time zone, where the controller grows the log, unless the set has a client write it by `stored-settings`; the
resource's `ETag` leaves it out. The `DateTime` of each Manager in the collection that the service root links runs in the
same way, on the clock of the controller that answers for the Manager. Where the set has a client write it by
`stored-settings` and does not set the clock there, it runs until a client writes it, and shows what was written from then
on. A `DateTime` that runs is in the `DateTimeLocalOffset` that a client stored beside it, at the same instant, so that the two
agree; one that is no offset, as `east` or `+24:00`, is shown as it was stored and leaves the date in the captured time zone. The
dates of a log's entries stay in the captured one. Any other `DateTime` is served as captured, as each is by a node that
replays a capture without a platform. An answer that the BMC relays has the BMC's `Date`, and in its body the times of the
controller that it comes from, as a resource of that controller has where the BMC answers with it expanded.

What a controller measures goes by the node's clock, which a client does not set: boots, timeouts, lockouts, sessions, a
report's refreshes and sensors. So a set of the clock ends no session and fires nothing. The operator API and the request
log tell the node's time too.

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
reset of the controller, or an AC cycle. Any reset of the controller before the restart is made stands for it, and a `surface-set` before it cancels it.
A restore ends whatever each controller's load reached, a relayed one's too, and cancels a restart not yet made. A stuck
state scoped to the surface also ends with a reset of the controller, while one scoped to the controller does not. A
relayed controller with a ladder counts the requests relayed to it. While it is slow, a request the BMC relays to it
waits out its delay before the BMC takes anything for it, and then meets the BMC's service as one just read; a request
the BMC answers itself, one it refuses for its credentials among them, waits nothing of it. In any other state its load
reached, the BMC answers for it in its not-ready form. Start the node with `--seed` to repeat
the draws. `status` lists each controller with a ladder among the `surfaces`, its state and `"by": "load"` while its
load holds it. `surface-set` replaces the state its load reached; a relayed controller takes none. A `connections`
threshold at or past the family's connection cap is refused as a limit the tree cannot reach.

### Firmware updates

A controller whose set has the `firmware-update` capability takes an image pushed to the update service's `HttpPushUri`
as the body, or to its `MultipartHttpPushUri` as the `UpdateFile` part of a form. It answers 202 with a `Location` for
the task it made, and the task is read at that path. The image is hashed as it streams and kept nowhere, so a client may
push far more than memory holds; one over the set's `maxImage` is refused unread, and the connection closes. An upload
must declare its length: a chunked one, or one with no `Content-Length`, is answered 411 unread and the connection
closes, and one of no bytes is refused as malformed. An answer to a body that was not read whole says `Connection: close`, and a
client that sends all of its body first can still read it. A form's `UpdateParameters` may hold members tyto does not read,
such as `ForceUpdate` or `Oem`; `Targets` and `@Redfish.OperationApplyTime` are held to their types, and where the set
states `targets`, an update writes only the firmware its `Targets` name, each with or without its leading slash: the one whose
version the resource shows, or all that the set's `targetFirmware` has it stand for
([capabilities.md][roost: capabilities.md#firmware-update]). What the digest names is the operator's expectation, if one
states it, else the tree's `images.yaml`: the versions the image sets land in the pending slots of the parts the
controller flashes, to be realised by the resets the hardware states, or the image is refused in the form the set names.
Where any digest is stated, an image none names is refused; where none is, it is taken and sets no version, and `status`
counts it as unmapped. An entry of [`images.yaml`][roost: roost.md#imagesyaml] with a `size` names an image by its first
bytes, so that a text of your own may be joined to the end, as some images are configured. The digest a run shows is of
the whole image as sent, the one `sha256sum` prints for your file, and so is the one an expectation gives; nothing else
of the text is kept or logged. Whoever has the image and this digest can try passwords for a text that you joined to it, so
put none in it that could be guessed. A run's `sets` are the slots it wrote, as `<component>.<firmware>`. The counts in
`status` are of every update the node has run, those that `updates` no longer lists included.

Where the set's `task` states `payload`, the task holds the request that made it as `Payload`: its method, path, headers that
name no login, and of a `SimpleUpdate` the parameters tyto reads, with no user name, password, token or query of an address; or
it says `HidePayload` alone. Where it states `monitors`, the task links a `TaskMonitor`, which answers a GET with 202 and the
task while that runs, and with its result once it has ended.

A set that also states `fetch` takes a `SimpleUpdate` too. Its `ImageURI` is fetched over the protocols `fetch` lists, among
`HTTP` and `HTTPS`, and the fetch is done before the answer, so the image is judged as a pushed one is and the 202 comes
after it. An address with no scheme, such as `192.0.2.1/fw.bin`, is fetched over the `TransferProtocol` the request names;
one with a scheme keeps it, whatever listed protocol is named beside it, as the DMTF's schema has it. A `TransferProtocol`
that `fetch` does not list is refused as a value not in its list; an address it cannot read, one with neither a scheme nor a
protocol or whose scheme is that of no listed protocol included, as one of the wrong form, which repeats the address without
any login, query or fragment it holds; and a body that is not an object of the right types as malformed, all before anything
is fetched. The fetch checks no certificate, takes no proxy from the environment and sends none of the request's credentials.
It follows at most three redirects, each to a protocol listed and an address with no login, under the `maxImage` of `fetch`,
or the set's own where it has none, and its `limit` (at most 30 minutes, 2 by default). A fetch that fails for any reason, a
404, an image over that bound, one cut short, one framed only by the connection's close, or no image at all included, ends in
the set's `fetchFailed` form, or in a task that ends in `Update.1.0.TransferFailed`, and says nothing of why. The run is
listed as a `simple-update`. While it fetches the controller is busy, as it is while it reads a pushed image, and goes on
answering its other requests; a controller reset, a level move or the client going abandons the fetch at once and waits for
nothing, and no slot is written.

A `fetch` that states `background` has the 202 come first, as soon as the request is found good, with a running task at 0 %. The
image is fetched after it, and the controller is busy until it has arrived, whether its client stays or goes. What is wrong with
the fetch or the image then ends that task in an exception, in the transfer, with the messages of the form that refuses it where
that is a task, and with none of its own where it is an answer. In a set without `phases` the machine may refuse the image then
too, and the task ends with the message that a pushed image would be answered with, the family's of a write that the machine
refuses, or with none where that has no body. A controller reset, a crash, a level move, a restore or the
node's end ends the fetch, and the run is `abandoned`.

A set that states `requires` takes an update only while what it states of the machine holds: the first that does not refuses the
update in its form, before any of an image is read or fetched, and the run says no `by`.

What is required, and a lockdown, are judged again once the image has been read or fetched. An update that one of them would
refuse by then is refused as one that comes then is, and writes no slot. Where its task was answered before the fetch, that task
ends in an exception, with the message of the refusal.

The two calls below ran against `tyto serve --roost testing/roost --platform update`. This one has the image of that digest
refused:

```
$ curl -s -H "$AUTH" -d '{"sha256": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", "refuse": "bad-image"}' \
      $O/update/expect
{"id":1}
```

Expecting a digest already expected, or more than 64, is a 409, as is any expectation or clear on a node whose
controllers take no updates; an expectation of a refusal no set states is a 400. A second image pushed while one is read
is refused as the set's `busy` form. The tasks are lost with the controller's reset and with a restore, and a level move
abandons an image still being read; the runs `updates` lists are the node's, and stay, and no task id is given twice.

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
the reset that realises it completes the run, and the task with it. A computer that is powered off and then on again
realises what a DC cycle of it does, as its power comes on. A set whose `task` states `completes: applied` has the task
`Completed`, at 100 %, as soon as the flash ends, and nothing changes it from then; the run stays in `activate` until
the client, or the operator, makes the reset. That is what some update clients expect, not what every BMC does. One
whose `task` states `completes: transferred` has it `Completed` once the image has arrived and is not refused, and the task shows
nothing of what the machine does with the image, a refusal of it included: the run does. A set
whose `activate` states `resets` has the controller make the reset by itself, once, as soon as the flash ends, as many
BMCs restart after their own update: its computer's `host-reset` or `dc-cycle` first, then its own `controller-reset`.
It is the reset a client asks for, so the BMC answers nothing while it boots, and its sessions and tasks go as they do
then. While the computer is in a power transition the controller waits for its end, and refuses another update as its
`busy` form. Where the machine refuses the reset for another reason, or the computer is off, the image waits as in a set
that states none. A reset of the controller, a crash or a restore that comes first ends the wait, and the controller
makes none: a snapshot holds the pending image and not the update. A `clock-advance` that goes past the flash's end stops
there for the reset, as it does for a schedule entry, and before one that is due at the same instant; one that goes past
the end of a power transition the reset waits for has it made within a second of that end. Until the verify and the apply end the controller is busy, and a second update is refused as
its `busy` form. A controller reset or a level move during the verify abandons the update; a client that goes once it
has the 202 abandons nothing. Once it is applying the update is the machine's, and runs on through a level move. What
takes a part's power ends its flash: a cut of AC, or a power-off or DC cycle that the chart carries to the part. So does
the controller that flashes it going away, by its own reset or with the unit's AC: a controller is on standby power, and
a chart that carries a power-off, standby or DC cycle to a part holding a controller's own image is refused. A warm
reset takes no part's power, and an OS that restarts or shuts down its host takes only what the chart carries the
power-off to, so a BMC's flash runs on through both. A part that is taken out loses its power too, and a flash of one
that is out is refused. An ended flash leaves what the firmware's `interrupted` rule says: the run is `interrupted` and
holds the first `outcome`, the task ends in an exception, and `status` counts it. A part left `dark` answers nothing,
and a controller whose own image it holds is down, through a return of AC and a restore of a snapshot, until `replace`
brings the part back; `reseat` does not. A part a rule may leave `dark` must have its serial bound, or the node refuses
the roost. A part left on `fallback` keeps its version and shows a mark a binding may read. Without `phases` an update
completes at once, but for an image that installs a computer: its run is in `apply` from the image's arrival, and it and
its task go on from there as in phases that state nothing, to the reset that realises the last of its versions. One that
the machine refuses is answered as a write is, with the family's form for a computer in a transition where it is in one.

In such a set a refusal by a task, armed or the image's own, runs as a taken update would until its phase: the 202 holds a
running task with the `transfer` and `verify` messages, the controller is busy, and its `lock` holds. The task ends in the
exception as the verify ends for a refusal in `verify`, or in `apply`, which it never begins; one in `activate` shows the
apply's messages from there and ends after the apply's time. Nothing is flashed. A refusal in `transfer` ends at once,
after the `transfer` messages, as every refusal does in a set without `phases`.

`update-stall` holds an update that sets versions in a set with `phases` in the phase it names, as a BMC whose update
hangs does, for no cause tyto models. It applies to updates as `update-refuse` does, by `controller`, `component`,
`count` and `window`, which choose the updates it holds when they are taken into their phases. Its count is spent only
by an update that reaches the phase: one refused, one that sets nothing, or one that ends before the phase takes none of
it. A window chooses and does not bound: an update a stall holds stays held once the window shuts, until it is cleared.
The update runs until it reaches the phase and then stays there however far the clock goes: its task is `Running`, or in
the `state` that the set gives its `activate`, at the phase's percent (0 in `transfer`, 25 in `verify`, 50 in `apply`,
75 in `activate`) with no end time, its run says `"stalled": true`, and the controller is busy, its `lock` holding as
the phase's would. Nothing of the stalled phase reaches the machine: a stall in `apply` shows the apply's messages and
flashes nothing. A stall in `activate` holds the run there even once a reset realises its images, holds back a reset the
controller would make by itself, and the task of a set with `completes: applied` is not completed before it ends.
Clearing the stall, with `update-stall-clear`, lets the update go on: the stalled phase runs whole from the clear. A
controller reset or a level move abandons an update stalled in `transfer`, `verify` or `apply`, and ends a stall in
`activate`, whose update then goes on as it would; so does a crash, whose controllers start again as after their reset.
A node none of whose controllers runs its updates in phases answers 409 to a stall and its clear; `updates` lists what
is armed under `stalls`.

Each of a task's messages holds its `MessageId` and `Severity`, and its `Message` and `MessageArgs` where they are known: the
text from the set's `task.messages`, else from the message registry that the capture holds, and the arguments from the set. A
text with a place that no argument fills is left out, as is all that nothing states.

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

The root of a node served with `--platform integrity --bundle b1 --test-ca --deployment-id lab`:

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

### Resets that a guard keeps

The hardware can put a guard on a computer's DC cycle, such as that a part is healthy. A cycle that a client asks for while the
guard does not hold is refused, and changes nothing. A set can have its controller take it all the same, by the act
[`dc-cycle-or-skip`][roost: capabilities.md#reset], for each way that a client can ask: the answer is then that of a cycle that is
done, the machine is not changed, and the cycle is not made up for once the guard holds. What else refuses a cycle, such as a
transition under way, a power constraint, or the guard on the power-on of a computer that a reset turns on, refuses this one
too. The guard is read once, as the cycle is asked for. An [event log](#event-logs-and-events) can tell of a cycle that was
skipped, and nothing else does.

### Event logs and events

A controller whose set has the `event-log` capability appends to its logs as the machine's events happen, by the model
the set states ([capabilities.md][roost: capabilities.md#event-log]), and `controller-log` appends an entry by its name.
An entry can also wait for a reset of the computer that a client asked the controller for, over Redfish or IPMI, or for one
that was [skipped](#resets-that-a-guard-keeps). It stands after those of what the machine did before the reset, and ahead of
those of what the reset does. There is none for a reset that is refused, or that adds nothing because one is under way or the
computer is off and stays so, nor for one that the operator, the computer's own OS or the controller by itself makes: a
graceful restart is of the OS. A controller told that a cycle is done which [a desync](#desync-a-controller-that-reports-state-out-of-step) keeps from the machine has the
entry.
The collection of a log lists what is appended in the form of what was captured, links or whole entries, or as the model's
`members` says.
With `event-service`, each entry appended is also an event: pushed to each destination a client subscribed, and written
to each client of the service's server-sent event stream. A controller that is down, booting, without AC or crashed,
logs and sends nothing, and what the machine does meanwhile is lost to it. A snapshot holds the logs; a restore puts
them back, drops the subscriptions clients made and ends every stream. A controller reset and a move to another level
end the streams too; a move carries the subscriptions clients made, and the events waiting for each, to the new level,
which lists them beside those of its own capture, less any a client deleted. A controller reset keeps them too. A factory default
drops them, and lists those captured again; the logs keep their entries over it.
[bounds.md](../bounds.md#event-logs-and-the-event-service) gives the limits.

#### Alarms

An alarm of the [hardware file][roost: roost.md#alarms] waits for a limit of a signal to be passed or for a key of the machine,
as `f:psu1.absent` for a supply that is out, and tells of it: by the health of a part, by entries in logs, with their events and
their records over IPMI, and by properties that show another value meanwhile. It is judged as the machine changes, so it stands
in the instant in which a part is pulled or a reading passes its limit, or once that has lasted `for` the time that it gives, by
the node's clock. [Set an alarm](#set-an-alarm) has how to read them, set others and turn them off.

The words of an entry are the log's, in the set of the controller. An entry is written from the change that appends it, with the
signal, the reading and the limit where its message has a placeholder for them, and names the resource that it is of as its
`Links.OriginOfCondition`, as its event does. An entry that names no origin has no such link, and its event names the entry.
The entry of the system event log of IPMI can be worked out from the record of the sensor that reads the signal.

- A reading that goes on past the limit appends nothing more, and a signal that lost its reading, as that of a part that is
  pulled, appends nothing of having come back.
- What is past a limit as the node starts appends nothing, and neither does a restore. A controller that comes up after a reset
  appends again only the entries of alarms that its log is to tell as `standing` and that stand then, after those of its reset. A restore ends a boot
  that was under way in the snapshot, so what stood then is told as the controller next comes up.
- A snapshot holds such an entry in its own words, so it says the same whatever becomes of the alarm.
- `controller-log` refuses one with 400, since an act has no reading to fill it with.
- A log whose model has `unsent` sends no event, though the event service is there and its stream opens.
- Where an alarm names a log and no entry, a standard message of DMTF stands in for words that nobody has recorded, and the
  [status](serve.md#read-the-runs-validity) lists it as `alarm <name>`, `provisional`. A rule of limits whose numbers are invented is listed too, as `limit <name>`.

A stated row whose source is `l:<signal>` shows the health that the limits of that signal give: OK, Warning past a caution, or
Critical. Whether a part, a system or a chassis shows a health of it too is in the platform's rows alone.

### Writes of objects and arrays

On a modelled node a PATCH of an object is one of its members, at any depth: each is judged and kept as if it were sent
alone, and those it leaves out stay as they are. An object without a member, `{}`, asks for nothing. A PATCH that names a
property and comes down to nothing, as `{"NTP": {}}`, is answered as done and changes nothing, an account's too. A body of
`{}`, or of annotations alone, has the family's `malformed` form.

A property that DMTF's schema marks as read-only, in the version that the resource's `@odata.type` names, has the family's
`notWritable` form. The family's data comes first: a property that it names as one that a client writes, as `pointers` of
`stored-settings` does, takes the write whatever the schema says. A resource that `stored-settings` keeps whole names none.
A snapshot that holds a value that a client could not have written so is refused as a whole.

`{}` is judged against what was captured at its place, whatever a client has written there since. Over a string, a number, a
boolean or an array it is refused as a value of the wrong type. Over a null, or at a property that the resource does not show,
it is refused as one that may not be written, unless it may: then it asks for nothing too, but where the property is the
machine's and has values of its own, which `{}` is none of.

Two limits, where Redfish has more:

- An array is taken whole, with the objects in it. Redfish has an element `{}` leave the one at its place as it is, null take
  it away, and an object given in part merge into it; here each is stored as given. A list that `pointers` keeps as `strings` does
  lose its nulls, and refuses `{}` as it does each element that is no text.
- A resource that [`stored-settings`][roost: capabilities.md#stored-settings] keeps whole takes no write of a member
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
any a client wrote. An account may end its own sessions; to end another's its role needs what the map says of a DELETE of a
session, `ConfigureManager` where it says nothing.

Accounts are numbered in the order they are made, those of the accounts file first. Where the BMC's family states
[`accountsByName`][roost: roost.md#profiles-defaults-and-imagesprofile] an account's id is its user name instead, as in
`/redfish/v1/AccountService/Accounts/admin`, and a rename over IPMI moves it. A name that makes no segment of a path is then
refused, and a node given an account file with one does not start. A PATCH sets an account's `Password` alone.

An account has an `ETag`, of what it reads as, unless the capture holds accounts and the first of them has none. A PATCH with an
`If-Match` of another tag is refused where the family states a form for that.

### Queries

A query of a GET is answered by the rules of the BMC's family ([`queries`][roost: roost.md#profiles-defaults-and-imagesprofile]),
and one that the capture holds the answer to by that answer. What a controller holds itself follows the rules too: its accounts,
its sessions, its tasks, its subscriptions and the entries of a log that it grows. So `?$expand=.` of the accounts gives those
there are now, `?$top=1` one of them, and a family that pages a collection pages it. The answer that the capture holds to such a
query is of what was there then, and is not given. A roost needs no key for this: on one written for an earlier version, which
answered a query of those collections as if it had none, the family's rules now hold, its refusals among them.

## Errors

A 400, a 403, a 409 and a 503 say why in a body, `{"reason": "<word>"}`, with the content type
`application/json`. The word is fixed: it is never made of what you sent. Every other refusal is a bare status, with no body and no content type, but for those of
[`graphql`](#ask-in-graphql), which all have a body of their own form. The API judges a
call in this order, and each step reads nothing the one before refused:

- **401**: The call bears no token of the node's. The answer carries `WWW-Authenticate: Bearer`. Nothing else is checked first.
- **404**: The path is not one of the API's, or the node does not hold the route (a machine act or `level` on a replay).
  `graphql` answers it with a reason where it is turned off.
- **405**: The method is not one the path takes; the answer carries `Allow`.
- **403**: The token may only read, and the call is the admin's alone.
- **413**: The body is longer than the route reads: 4 KiB for an act, 16 KiB for `machine-links`, `machine-inputs` and
  `alarms-set`, 1 MiB for
  `machine/identity`, 20 KiB for `schedule-add` and 32 KiB for `graphql`.
- **400**: The request is refused: the body is not strict JSON of the act's shape (a name twice, an unknown or missing
  member, an empty string, `null`), a value is refused (`25h` to `clock/advance`), or the node does not know the name.
- **409**: The node's state refuses a sound request.
- **500**: The node could not answer.
- **503**: Too many calls [wait](#wait-for-a-change) already.

The reasons a client can meet:

| Reason | Status | Meaning |
|---|---|---|
| `read-only` | 403 | The token [may only read](#a-token-that-may-only-read), and the call is the admin's alone |
| `bad-body` | 400 | The body is not the act's shape, or a value in it is out of range or not a word the act knows |
| `busy` | 503 | Too many calls [wait](#wait-for-a-change) already. Ask without `wait`, or later |
| `alarm-needed` | 409 | Another alarm that was set waits for the health that this one gives, and for no other. Clear that one first |
| `alarms-full` | 409 | The machine has 256 alarms, or those that were set would wait for over 16384 of its keys in all |
| `bad-request` | 400 | Refused, for a cause with no word of its own, such as a scale of the clock that it cannot run at |
| `invalid` | 400 | The machine does not know the target of the act, or the argument is malformed |
| `contradicted` | 400 | The numbers of a `machine-identity`, or the `serial` and the `resources` of a `machine-replace`, give one number two texts |
| `baseline-frozen` | 409 | A `machine-baseline` without `again` came after the first boot of a computer, or after another one |
| `too-many-numbers` | 409 | The machine would hold more numbers, after a `machine-identity` or a `machine-replace`, than a snapshot can |
| `no-controller` | 400 | The node has no such controller |
| `no-computer` | 400 | The node has no such computer |
| `call-not-taken` | 400 | The node has the controller, but it does not take that call: a lockdown of a relayed controller, or a failed apply of one that powers no host |
| `no-component` | 400 | No controller the refusal or stall may apply to flashes such a component |
| `no-surface` | 400 | The node has no such surface, or serves it at no level |
| `no-attested-part` | 400 | No controller attests such a part |
| `no-effect` | 400 | The controller's set states no such desync effect |
| `no-log` | 400 | The controller models no such log |
| `no-log-entry` | 400 | The log states no such entry |
| `faults-full` | 400 | The node holds all the protocol faults it can |
| `no-ipmi` | 400 | A fault of IPMI, on a node that serves no IPMI |
| `no-pin-target` | 400 | The pin names no resource that the controller answers |
| `no-refusal` | 400 | No controller states the refusal or form named |
| `unstated-apply` | 400 | The controller's set states no failed apply that shows that message |
| `no-bundle` | 400 | The platform has no such bundle |
| `bundle-refused` | 400 | The bundle was refused as a level for the node |
| `not-snapshot` | 400 | The body is not a snapshot this node could have saved |
| `no-entry` | 400 | A clear names an id the node does not hold, or a target with no pin |
| `limit-order` | 409 | The limits of the signal would be out of order, or their hysteresis as wide as the lower and the upper ones are apart |
| `limit-range` | 409 | The record that the sensor has over IPMI cannot hold the number, or the hysteresis is so wide that no reading would be back from the limit |
| `no-act` | 400 | The schedule takes no such act: it is none, the node does not hold it, or no entry may make it |
| `too-late` | 400 | The entry would fall due over 720 hours ahead, or past the last instant the node's clock reaches |
| `bad-question` | 400 | The question is no GraphQL, or asks for what the schema does not have |
| `too-deep` | 400 | The question has fields within fields more than 16 deep |
| `too-much` | 400 | The question visits more than 30000 parts, keys and places, has more than 1000 fields or more than 16 operations and fragments, its answer is too large, or it has so many variables, spreads and lists that it would take long to check |
| `graphql-off` | 404 | The node was started with `--graphql=false` |
| `conflict` | 409 | The node's state refuses, for a cause with no word of its own |
| `guest-console` | 409 | The host runs in a virtual machine or a program is its software, which alone writes its console |
| `not-running` | 409 | The host is off, starting or in a reset, so nothing writes to its console |
| `absent` | 409 | The part is out, so it has no link to set and no seat to sit badly in; or the controller is, so there is none to reset or to log |
| `ac-off` | 409 | The machine has no AC |
| `transition` | 409 | The power of the computer is changing, or it is in a reset |
| `install` | 409 | An image is being installed on the computer |
| `applying` | 409 | A part that the image is for is being flashed |
| `dark` | 409 | A flash left a part that the image is for dead, and it has to be replaced first |
| `linked` | 409 | A plant drives the machine over [the edge calls](#a-plant-drives-the-machine) and says this itself: an input that it gives, a feed of one of its cords, or the clock's scale. Act on the plant |
| `host-vm-clock` | 409 | The host runs in a virtual machine, whose clock the node's scale and advance cannot move |
| `bmc-emulator-clock` | 409 | The BMC runs from its firmware image in an emulator, on wall time, which the node's scale and advance cannot move |
| `bmc-emulated-request` | 409 | The BMC runs from its firmware image in an emulator, whose requests and answers the node never reads or rewrites: a fault that needs them, a pin or a desync |
| `bmc-emulated-simulated` | 409 | The call is on the simulated controller, or moves its level, or is of a snapshot, and the node's BMC is an emulated one |
| `hmc-emulated-simulated` | 409 | The node's HMC alone is emulated, so the node takes no snapshot, no restore and no level move of its simulated one, and refuses the calls on the HMC other than a reset or a reset to factory, and the pins, desyncs, failed applies, and refusals and stalls of updates that name it, and the attestation symptoms of a part that it alone attests. One of an update that names no controller is for the other controllers alone |
| `emulated-own-number` | 409 | The number is the controller's own, whose firmware runs in an emulator and keeps it itself or makes it up, and the board has no place where tyto could give it |
| `host-on` | 409 | The host that runs in a virtual machine is on or changing its power, so the node takes no snapshot and no restore |
| `snapshot-host-on` | 409 | The snapshot holds the host on or changing its power, which a virtual machine cannot be restored to |
| `bundle-not-followed` | 409 | The platform's firmware steps do not take the node to that bundle from here |
| `bundle-snapshot` | 409 | The bundle cannot hold the node's state |
| `pins-full` | 409 | The pin table has no room |
| `not-taken` | 409 | The node keeps no snapshot of that name: it has not been taken yet, or another was taken since |
| `no-reports` | 409 | The controller has no reports to stop or run |
| `not-logged` | 409 | The log appended nothing: it is full and stops, or its controller is down |
| `no-desync` | 409 | The controller's set does not desync |
| `desync-full` | 409 | The controller holds all the desyncs it can |
| `no-updates` | 409 | No controller of the node takes firmware updates |
| `no-capability` | 409 | The controller named takes no firmware updates, though another of the node's does |
| `expectations-full` | 409 | The node holds all the expectations it can |
| `already-expected` | 409 | The node already expects that digest |
| `arms-full` | 409 | The node holds all the refusals or stalls it can |
| `no-phases` | 409 | No controller of the node, or not the one named, runs its updates in phases |
| `surface-absent` | 409 | The controller has no such surface at the node's level |
| `controller-lost` | 409 | The controller runs from its firmware image in an emulator that was lost, or did not start: a reset, or a reset to factory, would start nothing. An AC cycle starts it again, and so does a `machine-reseat` or a `machine-replace` of its part |
| `controller-dark` | 409 | The part that holds the controller's own image is dark |
| `schedule-full` | 409 | 256 schedule entries are pending |
| `not-pending` | 409 | The schedule entry has fired, failed or been cancelled, or is firing |

A schedule entry that failed lists its `reason` beside its `status`, and the node's log line for it says it too.

A call that is refused changes nothing. A scenario's operator step may expect one of these by `expect: {status: 409}`; see
[scenarios.md](scenarios.md).

## Where to go next

- [operator-api.json](../reference/operator-api.json) holds every member of every body, and every status of every call.
- [serve.md](serve.md) says how to start the node and read its validity.
- [test-a-tool.md](test-a-tool.md) puts the acts, faults and pins to use in a test of a tool.
- [ipmi.md](ipmi.md) is the guide to a node's IPMI over LAN.
- [scenarios.md](scenarios.md) drives these acts from a scenario, so a run is repeatable.

[roost: capabilities.md#desync]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md#desync
[roost: capabilities.md#event-log]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md#event-log
[roost: capabilities.md#firmware-update]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md#firmware-update
[roost: capabilities.md#reset]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md#reset
[roost: capabilities.md#reset-keeps-sessions]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md#reset-keeps-sessions
[roost: capabilities.md#stored-settings]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md#stored-settings
[roost: keys.md]: https://github.com/sineferro/roost/blob/main/docs/reference/keys.md
[roost: roost.md#imagesyaml]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#imagesyaml
[roost: roost.md#hardwareyaml]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#hardwareyaml
[roost: roost.md#curves]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#curves
[roost: roost.md#limits]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#limits
[roost: roost.md#pcicomputernameyaml]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#pcicomputernameyaml
[roost: roost.md#profiles-defaults-and-imagesprofile]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#profiles-defaults-and-imagesprofile
[roost: roost.md#the-curve-of-a-mover]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#the-curve-of-a-mover
