# The roost check

`tyto roost check [DIR]` checks the roost at DIR, which `--roost` or `TYTO_ROOST` may name instead, the working directory by
default, as `tyto serve` would at a node's start.
What a roost holds, and every key of its files, is in [the roost reference][roost: roost.md] of the roost project.

It makes the check of [`roost check`][roost: roost.md#roost-check] first, which holds each file to its form and to the
files it names. Then it does what needs a simulator:

1. It admits each start as a node would: each platform tree at each bundle on its exposing set's primary capture, a machine
   with the switches the capture turns on or a sanitized capture of the roost; each bundle a scenario starts a machine of
   the tree on, with the switches its capture there turns on; and each capture a set lists beside its primary, on the
   first bundle that takes it, held as a start of it is, so that a node can model whichever capture of a set it serves.
2. It holds each operator step and each entry of each schedule of each scenario to [the operator API](operator-api.json): an
   act it does not have, a body it refuses or a status it does not answer is refused with the scenario's file and the
   step's or entry's index.
3. It holds each recipe of each emulation file, whatever level it is for, to
   [what tyto plays](../guides/emulate.md#what-tyto-plays), and each IPMI command of each scenario to
   [the cipher suites it serves](../guides/ipmi.md#what-it-does-not-do). What tyto cannot do is refused with the file and the
   pointer, as a start with `--emulate` and the scenario runner refuse it. The check needs no `--emulate` and starts no emulator.

It reads nothing outside a roost's layout, and of `captures/` only the sanitized captures a set names: one at a time, all of
them within one budget of bytes, twice the bound serve reads one capture within. Of the others it reads `capture.json` alone.

## How a start is admitted

The check holds the capture each start serves to the tree that models it, as `tyto serve --platform` does:

- The capture's family is the topology's family of the exposed controller.
- With an `image` key rule in the family, the image's name, cut into its parts, equals the set's `key.image` in every
  part: the `line` and `channel` the pattern names, and the `version`. A family with no image rule keys at most one set
  of the exposed controller by its own capture.
- Each unexposed controller that answered in the capture has a level in its entry's `levels`. Each entry of
  `levels` has a `key.relays` rule in the family, and a controller that answered shows that level as the version its
  rule's pattern cuts.
- Each exposed controller whose set the bundle selects answered in the capture.
- The family's profile relays only controllers its `fingerprint` marks, never `bmc`, and every controller that answered
  a relayed resource. Every join goes to a relayed controller, and every relayed controller has a join from an exposed
  one, but for one the tree's topology does not hold and the capture shows no trace of: the machine has none, and the
  node serves none. A trace is an answer, a failure at a path that names the controller, or a link there that nothing
  answered; a path names it where it is the member the family's key reads its level from, or a segment holds the
  `nameContains` mark of its fingerprint. A join with readiness `host-boot-complete` needs its `from` controller to power
  a computer with a boot progress.
- A capture shows the tags of its entry: a sanitized capture the host off where `hostPower` is `off` and on where it is
  not, and, where its `capture.json` records states, exactly the entry's `states`, and, where both it and the entry name
  a unit, the same `unit`. A capture that records its host's power as changed over its run is the primary's alone.
- Every write form but `precondition` and `annotated` has an answer, from the baseline or the family; its profile holds
  no negative limit, and no `connections` trigger of the exposing set's `surface-life` waits for as many connections as
  the listener's cap, the profile's `conns` or its default raised to at most 65536, nor a `sessions` one for as many as
  the session cap of the profile's `ipmi`, which it could never see.

A refusal there prints `<place> is refused: <reason>`. The place is the start's machine file, or
`platforms/<tree>/bundles/<bundle>.yaml with the capture <name>` for a start of a sanitized capture the platform cannot
model, or `platforms/<tree>` for a refusal of the tree's captures, key or joins, or the set file whose capture is
sanitized or declares defects, for a refusal of that capture or of what it declares, or of its tags; a reason may be
followed by a finer one. The platform cannot model a capture for a stated row, named as `row <n> of
controllers/<controller>/<level>.yaml` by its index in the set's `stated`, and how it is refused, such as `matches no
captured place`; for the stated rows of the bundle over a bound together, naming which: `the stated rows are more than
the bound`, `are tried at more paths and pointers than the bound` or `bind more places than the bound`; for hardware
that cannot run at this start, as an event in `keptClearedOn` that never reaches a part the capture gives a health; or, where nothing finer is known, for the step of the model that refused it, such
as `the machine does not start at the state the capture shows`.

A sanitized capture the checkout does not hold is no refusal: the check lists the set that names it on standard output,
as `<file> lists what is not in captures/sanitized: /captures/0`, with the place of each in the file, checks the rest, and exits
0 if nothing else fails. Serve refuses it.

Nor are captures that hold neither the marker nor the sanitizer's stamp. The check gives one line with their number and what to
do about them.

The reasons:

| Reason | Exit |
|---|---|
| the roost's families do not load | 4 |
| the platform tree does not load | 4 |
| the capture it names is missing or refused | 4 |
| a capture the platform tree lists does not hold | 4 |
| the capture is not the one the tree's sets are keyed by | 4 |
| a capture's tags do not hold | 4 |
| the capture holds no answer of a controller whose set the tree selects | 4 |
| the capture's family is not among the profiles | 4 |
| the family's profile relays a controller the node does not serve, or none the capture relays | 4 |
| a join's readiness needs a host that boots | 4 |
| the family's profile has a negative limit, or a surface trigger or load step waits for more connections or sessions than it allows | 4 |
| the family's profile gives no form for a write the node must answer | 4 |
| the platform cannot model the capture | 4 |
| it asks what the simulator cannot do: a recipe of an emulation file, or an IPMI command of a scenario | 4 |

A tree whose bundles that serve IPMI differ in the `ipmi.users` of their family is refused by the check of `roost check` already,
in the words that its reference gives. `tyto serve` refuses it too, as `the tree's bundles that serve IPMI differ in the
ipmi.users of their family`, exit 4.

## Output and exit codes

A roost that passes is named first on standard output, by [its digest][roost: roost.md#digests], and the revision label
beside it when one is given. A line for each notice follows:

```
$ tyto roost check --roost-revision v1.4-2-g9c1d site
roost sha256:5f0c...e1 revision v1.4-2-g9c1d
scenario is no directory that a roost has, so nothing in it was checked
```

That notice is of a stray directory, or link, at the roost's top, which may be a kind's name misspelled: here `scenarios/`.
Others are of what a family's IPMI states and [a node does without](../guides/ipmi.md#what-a-node-does-without), and of a
resource that a capability of a set has a client PATCH while the capture shows it with no `Allow`, or with one that lacks PATCH:
a node answers each such PATCH 405 whatever the set states. The notice names the resource once, and PATCH is to be added to its
`Allow` in the capture. A pointer of `stored-settings` names no resource, so that the notice is of the pointer, and only where no
resource that holds it has PATCH. Another is of a message id that a set names for a task, in a phase or a refusal, where neither
the set's `task.messages` nor a registry of the capture gives its text, or where an argument is missing: the task then shows the
message with no `Message`, which a strict client may not read. There is one for each id. The message that a failed fetch ends in
is given one only where the set names it.

A notice is also of each stated row where the capture shows a health that the alarms and the limits of the hardware do not
give at the start, as `platforms/<tree>/controllers/<set>.yaml row 4 shows OK of gpu2, which is Critical at the start by the alarm
gpu-hot-part: a node serves that, from machines/limits.yaml`. Of a health that alarms which are off would give it says
`by alarms that are off`. It refuses no start:
[the node serves the worse of the two](../guides/operator.md#follow-the-machine). A limit whose number is another in the capture
than in the hardware file is refused, by its row.

Three more are of what makes an alarm go unseen: a part that an alarm gives a health and that the `statechart` puts below no computer, where the
machine has one computer, so that the `health-rollup` of the computer never tells of it; a property that an alarm sets
and that no capture of the tree has, told once each of them was read; and a sensor that shows the health its
limits give while its family says nothing, in `bodies.invalid`, of a sensor that reads nothing. Such a sensor of a part without
power keeps its captured reading, and is `OK`.

`tyto serve --roost` reports the same digest in its status, as `roostDigest`, and the reports of `make scenarios` and
`make gate` name it. The status lists in `captures` each sanitized capture the node has served, the one it started on and
each a move of bundle took it to, by `name` and `digest`; the scenario runner names those its nodes served after its
results. The check takes no capture digest.

`--roost-revision`, or `TYTO_ROOST_REVISION`, is an opaque label shown beside the digest: at most 128 bytes of
printable ASCII with no space, none when empty. tyto reads nothing into it and runs no version control: the make targets
fill it from `git describe` of the roost, where the roost is the top of a git work tree of its own, and leave it empty
elsewhere; `ROOST_REVISION=<label>` gives another. Status reports it as `roostRevision`.

The check stops at the first refusal and prints one line naming the place and the reason:

```
$ tyto roost check site
tyto roost check: machines/unit2.yaml is a machine of a platform tree that no set of the tree names
$ echo $?
4
```

| Exit | Meaning |
|---|---|
| 0 | the roost passed |
| 2 | usage: a bad argument or revision label, or a directory that is not there or cannot be used |
| 4 | the roost is refused |
| 5 | an internal error |

[roost: roost.md]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md
[roost: roost.md#digests]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#digests
[roost: roost.md#roost-check]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#roost-check
