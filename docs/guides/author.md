# Start a platform tree from a capture

`tyto roost scaffold` writes the repetitive files of a platform tree from one sanitized capture. `tyto roost gaps` lists
what a capture shows that the roost does not yet say. Both read a capture only after its sanitize report verifies, and
neither prints a value of it. Every flag and exit code is in [cli.md](../reference/cli.md) and
[exit-codes.md](../reference/exit-codes.md).

You need a roost holding a sanitized capture in `captures/sanitized/<name>`, its `<name>.sanitize-report.json` beside it,
and the family the capture belongs to. [capture.md](capture.md) takes a capture; [first-roost.md](first-roost.md) makes a
roost and a family by hand; [characterize.md](characterize.md) runs both aids in the whole loop, on a simulated unit.
Neither aid writes or lists anything of IPMI over LAN, which a capture of Redfish does not show: state that by hand, as
[ipmi.md](ipmi.md#state-it-for-a-platform) says.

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
`tyto capture verify` verifies it; give the `--denylist` your own verify runs take, and keep the waivers each capture was
sanitized with in the roost as `waivers/<capture>.jsonl`, or a capture that is clean only under them is refused.
`--waivers` names one capture's instead, so it needs `--capture`. A body of the capture that strict JSON refuses is
declared a defect in the capture's entry of the set written, by its path and the way it breaks, as a declaration by hand
takes it: one a set of the roost declares already is copied, and one none declares is declared and said on standard
error, `tyto roost scaffold: declared a body strict JSON refuses: <path> <fault>`. A declaration covers its path alone.
A broken body the tree is built from, a system, chassis or manager of any controller, is not declared: the capture is
refused, as strict JSON refuses it.

What is written, always as new files:

- the topology: the BMC, and each controller the capture shows, relayed behind it with a join to each. A controller the
  profile of the capture's image relays is shown where it answered, and dark where the capture shows a trace of it and
  no answer: a failure at a path that names it, or a link there that nothing answered. A path names it where it is the
  member the family's key reads its level from, or a segment holds the `nameContains` mark of its fingerprint; a path
  the BMC answered itself is the BMC's. A dark controller is written at a stand-in level, listed as `dark-<id>`. Each
  relay written is said on standard error, `tyto roost scaffold: relay <id> at <level>: ...`, ending `the level its
  answer gives, as the family's key reads it` or `a stand-in level, as it answered nothing`. One the capture shows no
  trace of is not written, whatever the family declares: the machine has none, and a node served on the tree serves
  none. `roost check` refuses a tree that leaves out a controller its capture shows. A capture that relays a controller
  its image's profile does not is refused. A join waits for the host's boot (`host-boot-complete`) where the capture
  shows the host on and past its POST. Where it does not, as with the host off, a boot progress of `None` or a POST
  stage, or none at all, the join answers `always`, a stand-in listed as `relay-readiness`;
- the hardware: the computer, a signal for each measure the capture shows that holds its reading, and the wiring and
  statechart a run needs. The boot completes at the last state the capture shows only where the host is on and past its
  POST: a host that is off shows the state it was left at, and one mid-POST a stage, so neither gives one, and the tree
  then models no boot progress;
- a bundle, and one controller set for each controller at the level the capture shows, naming the capture and binding
  the places that show the host's power, the BMC image and the measures. A relayed controller that answered is at the
  level the family's `key.relays` rule reads from the capture; where the rule is missing or does not read it, no tree can
  be keyed by the capture, and the scaffold is refused until the family's key reads it;
- the states the capture records, when it records any, and the unit it records, as `tyto capture tag --unit` gives it,
  as its entry's `unit`;
- with `--machine <name>`, `machines/<name>.yaml`: a style for each controller that answered and each answered resource
  as plain data. The set lists the capture first, its primary, which `roost compare` holds the tree to, and the machine
  beside it, which scenarios start. The file holds bodies copied from the sanitized capture, out of its report's reach:
  review it and commit it as any machine file. It is held to a machine file's limits, and with the roost's machines to
  the limits they share ([roost.md](../reference/roost.md#limits)), so a capture of more resources than one sequence of a
  machine holds, or one the roost's machines leave no room for, is refused.

A platform tree that is there already is never written into, whatever it holds, and no file that is there is touched:
the command exits with the policy code and writes nothing. A run that fails part way, or that SIGINT or SIGTERM ends
(exit 13) while it reads, plans or writes, removes what it made and nothing else; where a removal fails, it says that
what it wrote could not all be removed.

What the capture cannot give is not invented. The scaffolded signals are a stand-in, listed in a node's status as
provisional, and so are the host's timings and a join that answers always for want of a boot to wait on. Replace them
with what you learn of the machine, then run `gaps`.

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
| `fingerprint` | answers the family's fingerprint marks name no controller of |
| `image-key` | the BMC's firmware inventory names its image, and the family has no image key rule |
| `unkeyed` | the family's key cannot read the BMC's image (`/key/image`) or the level of a relayed controller that answered (`/key/relays/<id>`), so `roost scaffold` refuses the capture; the proposal says what keeps the key from reading it, and where the family has no rule for a relay, proposes one over the member the relay answered with its level (the judgements are listed below) |
| `page-size` | a collection the capture shows in pages is of a type the family states no page size of |
| `defect` | answers at a path are JSON that strict JSON refuses, for a name given twice or text that does not decode, and the set naming the capture does not declare them; serve refuses the capture until it does |
| `untagged` | no set of any platform tree names the capture |
| `unlinked` | a set keyed by the image this capture shows names a machine and no capture, so what it binds cannot be compared with this capture; no measure is listed for a capture that is untagged and has one |
| `refused` | over every capture of the roost, a capture that cannot be read: the line ends with why, in the words of its refusal |

A capture `--capture` names that cannot be read is refused, as `scaffold` refuses it. Over every capture of the roost, one
refused for what is its own, a report that is missing or cannot be held to its rules, its family or what the importer
refuses of it, is listed as `<capture> refused - 1 <why>` and the others are read. A capture of a family neither the
roost nor tyto has that did not complete says so, since `tyto capture tag` gives no family to an incomplete capture. A
leak is no gap: a capture whose verify finds a value, as a `--denylist` entry it still holds, refuses the run with the
exit of a policy refusal, as a capture that carries the `UNSANITIZED` marker, or whose marker cannot be looked for,
does, and as a roost whose sets cannot be read does. At most 4096 gaps of a class are listed
for a capture, so that many measures leave room for the rest; a line `<capture> more - <n> -` counts those left out.

An `unkeyed` proposal says one of these:

- `the capture holds no answer at the member the key reads`: the member is missing, or is a body strict JSON refuses;
- `the capture holds no answer of this controller at the member the key reads: another answered it`;
- `the member the key reads gives no one text at its pointer`;
- `the key's pattern does not cut the name the member gives: write one that does`, for the image. For a relay, a
  pattern is proposed in place of the family's, fitted to the names the member gives in every capture of the family:
  the family's own with its version widened to any word, `the family's pattern is kept, its version widened to any
  word: narrow it to the levels the controller gives`; else the whole name; else a word of the name with a digit, a
  dotted one first, `the pattern cuts word <n> of the name as the level: check it is the controller's version`. A
  pattern is proposed only where it cuts every name to a level, a token a set can be named by that is not shaped as a
  unit's own, as a serial or a date stamp is, and to one level for them all, as captures of separate units on one
  firmware share it, unless the names differ in a version: in one place, holding a dotted word in each that is no
  unit's own, as `HMC 1.2.3` and `HMC 1.4.0` do. Then each capture's level is cut from its version. Where the names
  differ in a word shaped as a unit's own, even beside a version, none is proposed: `a word of the name the member
  gives may be a unit's own, as a serial is, and is not proposed as the level: write the pattern by hand`. Where they
  differ in a word with a digit that no version explains, as a build number beside a shared version, `the names the
  member gives differ between the captures in a word no dotted version explains, so none is proposed: write the
  pattern by hand`. Where no pattern cuts the names, `no word of the name the member gives reads as
  a level: write the pattern by hand`, and where the member gives no text, `no member the controller answered gives one
  text: write the pattern by hand`. A judgement holds no YAML and replaces nothing, so it is printed `# at:`;
- for a relay the family has no rule for, a rule over its manager's `FirmwareVersion` or an inventory member's
  `Version`, the first whose names a pattern is fitted to as above, with `the pattern takes the whole name as the level:
  cut it shorter where the name holds more` where it takes the whole name; where it answered neither, `no member the
  controller answered names its level: write its rule by hand`; and where the family's
  key has no model and board and none is proposed, `the family's key names no model and board, which the controller's
  rule needs beside it: write them first`, since a key reads a model and a board whenever it reads anything.

An `untagged` capture is proposed into the set it fits: a set that lists captures, of a controller its tree's topology
gives the capture's family, keyed by the image the capture shows, or by none where the family's key reads none, in a
tree whose listed captures each show the capture's own system and chassis model. The model is the one the family's key
reads, or else the `Model` of the first system and chassis. The entry carries the conditions the capture shows on that
tree, as `roost check` reads them (the host is off where every place the tree binds the host's power to is off), and
declares the bodies it breaks, as `roost scaffold` writes one. It is proposed only where the tree takes it, as its
loader holds a set's captures, where the tree holds every relayed controller the capture shows, and where `roost check`
would model the capture listed, on the first bundle at the levels it shows whose set it is listed in: where the rows of
the bundle's sets bind a place the capture does not show, or the capture shows its host booted with the host off, the
proposal is judged, naming the bundle and the refusal. A set that lists a
machine and no capture, the one an `unlinked` gap names, takes the capture as its primary, ahead of the machine, where
the capture is keyed by an image and each machine the set lists shows the capture's system and chassis model: the
fragment replaces the set's `captures`, judged `check the machine was made of it`, and once it is in, `gaps`, the
proposal and `roost compare` all hold the tree to the capture. Where neither the capture nor the set is keyed by an
image, or a machine shows another model or none, it is judged. A capture keyed by an image, at a level of its BMC that
the tree of its model holds no set of, joins that tree as a further level set: the proposal makes
`controllers/bmc/<level>.yaml`, keyed by the image and listing the capture, with the rows of its host's power and image;
adds the level to the topology's `levels`; and makes a bundle at it, each relay at the level the capture shows, its
`components` left out and judged for you to state, as a firmware's version is the capture's own text. The tree
is the one whose listed captures and machines each show the capture's model; the set is proposed only where the tree
holds a set of each relay at that level, takes the entry, and `roost check` would model the capture on the new bundle,
and never in a tree of another model. The set, its level and its bundle are proposed together or not at all. A
capture the proposal lists has its measures bound in the same proposal, in the set it goes in: a measure the set of
another level of the controller binds in a row of that place alone is bound to the signal that row names, which the
two rows share, and one a row of a pattern binds there is judged, for its row to be written by hand. A measure at a
place another bundle that selects the set it would go in binds in a set of its own, as a tree scaffolded before a
relay's measures went in the relay's set binds them in the BMC's, is bound in the set that lists the capture, sharing
that row's signal, or judged where that row is a pattern's or names a signal the tree does not hold, where no set
of the tree lists the capture, or where a set of that bundle lists it: a second row in the shared set would bind the
place twice where `roost check` starts the other bundle. A run over every
capture proposes nothing twice, and each capture reads the roost as what the run proposed before it would leave it: a
second capture's rows, its listing and the room it has are judged against the first's level sets, bundles, rows and
listings, so that what the run proposes, applied together, `roost check` takes. Of two captures whose proposals
exclude each other, the one the run proposes for first holds.
Otherwise the proposal is judged and holds no YAML: where
no set fits, or the family's key does not read the image a set is keyed by; where the capture shows no model, or no
capture the tree lists shows its model, or one cannot be read; where several sets fit; where the tree does not load or
refuses the entry; where the capture shows a relay the tree does not hold; where a broken body is at a path no set can
declare; and where a capture the set lists shows the same conditions. A capture's unit is a condition: where two
captures of the same conditions come from separate units, tag each with its own,
`tyto capture tag --in captures/sanitized/<name> --unit <label>`, give the entry listed its `unit`, and propose again.
A `defect` of a capture no set names is judged with no YAML: the entry that lists the capture declares it, and the
measures of such a capture are judged in one fragment where no proposal lists it, since no tree binds them until it is.
A measure is a gap where no row of the sets of the bundle that starts the capture binds its place, as a binding reads
the rows over the capture: a row of a pattern binds every place it matches.

A pointer is a location in the file or the capture, never a value. Without `--capture`, every capture of the roost is
listed. `--json` prints one object, `{"captures": [{"capture": ..., "gaps": [...], "more": n}]}`, where `more` counts the
gaps past the bound that are not listed, and a capture that cannot be read has no gaps and a `refused` member that says
why. The bound is on each class, each keeping its first gaps, so a capture of many unbound measures still lists its other
classes. A measure is listed for each tree that names the capture and does not bind it.

`gaps` exits 0 when there is nothing to list, 1 when it lists gaps or a capture refused. A roost that holds no captures prints the line `the roost
holds no captures to compare` (`--json` adds an `empty` member with the same words) and exits 0: that is no error, and it is
no claim that anything is covered.

### Proposals

`tyto roost gaps --propose` prints, in place of the gaps, the YAML that would close each, and writes nothing:

```
---
# proposed: unit1 error-form 3
# file: families/relayed.yaml
# at: /defaults/errors/code
value: Base.1.5.0.
from: capture
```

Each fragment goes in its `file` at its `at` (a JSON Pointer; a list's entries are appended to the list there),
replaces what is at its `replaces`, or is a new file where it says `create`. Put it in by hand, then run `gaps` and
`roost check`. A `# judgement:` line is a call for you to make: a counter's rate, what a state is, which of several
members names the image. A `# needs capability:` line names what a roost cannot state yet; where nothing can be, the
fragment holds no YAML. A key the file states already is never proposed again, so change one that differs by hand.
What is printed of the capture as it holds it is this, and no more: resource paths, as the sanitized capture names
them, in rows, signal names, roles and broken bodies' declarations, a broken body's query with them (a role whose path
may name a part by an id of the unit's own is judged, not printed, and `roost scaffold` writes the same paths); a
gauge's reading, a number; a relayed controller's level, a version token; collection type names; header names; and the
member names of the unauthorised answer's body. Names and forms are at most 64 characters. Every other text is a form
tyto knows the shape of, as a registry's code or message id, a type, a severity, a content type, or is left blank, and
a number in an answer's body is 0. A capture read as the `dmtf` baseline gets a new family named for the capture,
`families/<capture>.yaml` on `baseline: dmtf`, with the `tyto capture tag --family` that reads the capture as it. A
capture's name is the roost's own, so no captured value names the family. Every gap is proposed for or judged, so
`--propose` exits 1 when there is a gap and 0 when there is none. The gaps past the bound on a class are counted on a
last line, `# more: <capture> <n> gaps past the bound of their class are not proposed: do what the fragments of that
class say, then propose again`.
