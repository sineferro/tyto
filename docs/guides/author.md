# Start a platform tree from a capture

`tyto roost scaffold` writes the repetitive files of a platform tree from one sanitized capture. `tyto roost gaps` lists
what a capture shows that the roost does not yet say. Both read a capture only after its sanitize report verifies, and
neither prints a value of it. Every flag and exit code is in [cli.md](../reference/cli.md) and
[exit-codes.md](../reference/exit-codes.md).

You need a roost holding a sanitized capture in `captures/sanitized/<name>`, its `<name>.sanitize-report.json` beside it,
and the family the capture belongs to. [capture.md](capture.md) takes a capture; [first-roost.md](first-roost.md) makes a
roost and a family by hand; [characterize.md](characterize.md) runs both aids in the whole loop, on a simulated unit.

## Scaffold

```
$ tyto roost scaffold --roost site --capture unit1 --platform unit
platforms/unit/bundles/b1.yaml
platforms/unit/controllers/bmc/L1.yaml
platforms/unit/hardware.yaml
platforms/unit/topology.yaml
$ tyto roost check site
$ echo $?
0
```

`--capture` is a name, or the capture's directory under the roost's `captures/sanitized`. A capture that carries an
`UNSANITIZED` marker, has no report, or whose report does not verify is refused, and so is one whose family the roost
lacks: record the right one with `tyto capture tag --in DIR --family NAME` first. The report is verified as
`tyto capture verify` verifies it; give the `--denylist` and `--waivers` files your own verify runs take, or a capture
that is clean only under them is refused. A body of the capture that strict JSON refuses is read only where a set of the
roost already names the capture and declares it a defect; the scaffold copies those declarations into its own entry.

What is written, always as new files:

- the topology: the BMC, and each controller the family's fingerprint tells the capture's answers apart as, relayed
  behind it with a join to each. A controller the profile of the capture's image relays, but that answered nothing in the
  capture, is joined too, and is dark in the capture: its entry gives it no level, and its level in the tree is a
  stand-in no capture shows, listed in a node's status as the provisional divergence `dark-<id>`. A family that relays
  nothing at an older level says so under that image's row, as `profile: {relays: {<id>: null}}`, and the scaffold then
  writes no relay; a capture that relays a controller its image's profile does not is refused. A join waits for the host's
  boot (`host-boot-complete`) where the capture shows the host on and past its POST. Where it does not, as with the host
  off, a boot progress of `None` or a POST stage, or none at all, the join answers `always`, a stand-in listed as
  `relay-readiness`;
- the hardware: the computer, a signal for each measure the capture shows that holds its reading, and the wiring and
  statechart a run needs. The boot completes at the last state the capture shows only where the host is on and past its
  POST: a host that is off shows the state it was left at, and one mid-POST a stage, so neither gives one, and the tree
  then models no boot progress;
- a bundle, and one controller set for each controller at the level the capture shows, naming the capture and binding
  the places that show the host's power, the BMC image and the measures. A relayed controller that answered is at the
  level the family's `key.relays` rule reads from the capture; where the rule is missing or does not read it, no tree can
  be keyed by the capture, and the scaffold is refused until the family's key reads it;
- the states the capture records, when it records any;
- with `--machine <name>`, `machines/<name>.yaml`: a style for each controller that answered and each answered resource
  as plain data. The set then names the machine in place of the capture, so `gaps` cannot follow the set back to the
  capture and says so (`unlinked`). The file holds bodies copied from the sanitized capture, out of its report's reach:
  review it and commit it as any machine file. It is held to a machine file's limits, and with the roost's machines to
  the limits they share ([roost.md](../reference/roost.md#limits)), so a capture of more resources than one sequence of a
  machine holds, or one the roost's machines leave no room for, is refused.

A platform tree that is there already is never written into, whatever it holds, and no file that is there is touched:
the command exits with the policy code and writes nothing. A run that fails part way, or that SIGINT or SIGTERM ends
(exit 13) while it reads, plans or writes, removes what it made and nothing else; where a removal fails, it says that
what it wrote could not all be removed.

What the capture cannot give is not invented. The scaffolded signals are a stand-in, listed in a node's status as
provisional, and so are the host's timings, a join that answers always for want of a boot to wait on, and a dark relay's
level. Replace them with what you learn of the machine, then run `gaps`.

## Gaps

```
$ tyto roost gaps --roost site
unit1	quantity	platforms/unit/controllers/bmc/L1.yaml	1	/redfish/v1/Chassis/1/Power#/PowerControl/0/PowerConsumedWatts
$ echo $?
1
```

A line is the capture, a class, the file that would say it, a count, and where. The classes:

| Class | A gap when |
| --- | --- |
| `answer-form` | the capture shows an answer whose form the family states none of |
| `header-order` | the unauthorised answer's headers are in an order the family does not state |
| `etag-form` | the capture's ETags have a form the family does not state |
| `error-form` | its failures have an envelope, code or message id the family does not state |
| `quantity` | a measure the capture shows that no stated row of the tree binds |
| `state`, `level` | a state or level the capture records that the set's entry for it does not tag |
| `untagged` | no set of any platform tree names the capture |
| `unlinked` | a set keyed by the image this capture shows names a machine and no capture, so what it binds cannot be compared with this capture; no measure is listed for a capture that is untagged and has one |

A pointer is a location in the file or the capture, never a value. Without `--capture`, every capture of the roost is
listed. `--json` prints one object, `{"captures": [{"capture": ..., "gaps": [...], "more": n}]}`, where `more` counts the
gaps past the bound that are not listed. The bound is shared among the classes, each keeping its first gaps, so a capture
of many unbound measures still lists its other classes. A measure is listed for each tree that names the capture and does
not bind it.

`gaps` exits 0 when there is nothing to list, 1 when it lists gaps. A roost that holds no captures prints the line `the roost
holds no captures to compare` (`--json` adds an `empty` member with the same words) and exits 0: that is no error, and it is
no claim that anything is covered.
