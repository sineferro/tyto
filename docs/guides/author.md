# Start a platform tree from a capture

`tyto roost scaffold` writes the repetitive files of a platform tree from one sanitized capture. `tyto roost gaps` lists
what a capture shows that the roost does not yet say. Both read a capture only after its sanitize report verifies, and
neither prints a value of it. Every flag and exit code is in [cli.md](../reference/cli.md) and
[exit-codes.md](../reference/exit-codes.md).

You need a roost holding a sanitized capture in `captures/sanitized/<name>`, its `<name>.sanitize-report.json` beside
it, and the family the capture belongs to. [capture.md][roost: capture.md] takes a capture;
[first-roost.md][roost: first-roost.md] makes a roost and a family by hand; [characterize.md](characterize.md) runs both
aids in the whole loop, on a simulated unit. Neither aid writes or lists anything of IPMI over LAN, which a capture of
Redfish does not show: state that by hand, as [ipmi.md](ipmi.md#state-it-for-a-platform) says.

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
refused, as strict JSON refuses it. Nor is a broken service root, whose links are read: the capture is refused at it.

What is written, always as new files:

- the topology: the BMC, and each controller the capture shows, relayed behind it with a join to each. A controller the
  profile of the capture's image relays is shown where it answered, and dark where the capture shows a trace of it and
  no answer: a failure at a path that names it, or a link there that nothing answered. A path names it where it is the
  member the family's key reads its level from, or a segment holds the `nameContains` mark of its fingerprint; a path
  the BMC answered itself is the BMC's. A dark controller is written at a stand-in level, listed as `dark-<id>`. Each
  relay written is said on standard error, `tyto roost scaffold: relay <id> at <level>: ...`, ending `the level its
  answer gives, as the family's key reads it` or `a stand-in level, as it answered nothing`. One the capture shows no
  trace of is not written, whatever the family declares: the machine has none, and a node served on the tree serves
  none. `tyto roost check` refuses a tree that leaves out a controller its capture shows. A capture that relays a controller
  its image's profile does not is refused. A join waits for the host's boot (`host-boot-complete`) where the capture
  shows the host on and past its POST. Where it does not, as with the host off, a boot progress of `None` or a POST
  stage, or none at all, the join answers `always`, a stand-in listed as `relay-readiness`;
- the hardware: the computer, a signal for each measure the capture shows that holds its reading, and the wiring and
  statechart a run needs. A reading in exponent form is held as its plain decimal, where serving that gives the form the
  capture has and it has no more than 9 digits before the point and 6 after. One past those digits, such as `1.5e-254`, is
  held as it is captured, by a signal that never moves and that no other may read. One that serving does not give back as
  captured, such as a quoted one or `12.5e-9`, gives no signal, as a reading that is no number does, and a proposal judges
  its measure in words of its shape. The boot completes at the last state the capture shows only where the host is on and
  past its POST: a host that is off shows the state it was left at, and one mid-POST a stage, so neither gives one, and
  the tree then models no boot progress;
- a bundle, and one controller set for each controller at the level the capture shows, naming the capture and binding
  the places that show the host's power, the BMC image and the measures. A relayed controller that answered is at the
  level the family's `key.relays` rule reads from the capture; where the rule is missing or does not read it, no tree can
  be keyed by the capture, and the scaffold is refused until the family's key reads it;
- the states the capture records, when it records any, and the unit it records, as `tyto capture tag --unit` gives it,
  as its entry's `unit`;
- with `--machine <name>`, `machines/<name>.yaml`: a style for each controller that answered and each answered resource
  as plain data. The set lists the capture first, its primary, which `tyto roost compare` holds the tree to, and the machine
  beside it, which scenarios start. The file holds bodies copied from the sanitized capture, out of its report's reach:
  review it and commit it as any machine file. It is held to a machine file's limits, and with the roost's machines to
  the limits they share ([roost.md][roost: roost.md#limits]), so a capture of more resources than one sequence of a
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
| `fingerprint` | answers the family's fingerprint marks name no controller of, but for the known ones below |
| `image-key` | the BMC's firmware inventory names its image, and the family has no image key rule |
| `unkeyed` | the family's key cannot read the BMC's image (`/key/image`) or the level of a relayed controller that answered (`/key/relays/<id>`), so `tyto roost scaffold` refuses the capture; the proposal says what keeps the key from reading it, and where the family has no rule for a relay, proposes one over the member the relay answered with its level (the judgements are listed below) |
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

Some answers no mark can name: a BMC's web server may tag the Redfish service's own documents as it tags files. Those at
`/redfish/v1/$metadata` and `/redfish/v1/odata`, and at or under `/redfish/v1/JsonSchemas`, `/redfish/v1/Schemas` and
`/redfish/v1/Registries`, are known, not open. A line counts them, `--json` gives the count as the capture's `known`
member, `--propose` says nothing of them, and with nothing else listed `gaps` exits 0:

```
unit1	known	-	3	/fingerprint/controllers
```

One of them whose `ETag` has the digits the marks give a relayed controller, but whose other headers do not agree, may
be the relay's answer, and stays a `fingerprint` gap. The count of digits, in a weak tag or one of several too, is all
that keeps it open: a file the BMC serves may have the same charset or `Pragma` as a relay's answers, so those marks are
not read here, and an answer of a relay that has no `etag` mark, or that came without its tag, is counted as known. An
unnamed answer at any other path, that relay's too, is always a gap.

An `unkeyed` proposal says one of these:

- `the capture holds no answer at the member the key reads`: the member is missing, or is a body strict JSON refuses;
- `the capture holds no answer of this controller at the member the key reads: another answered it`;
- `the member the key reads gives no one text at its pointer`;
- `the key's pattern does not cut the name the member gives: write one that does`, for the image. For a relay, a
  pattern is proposed in place of the family's, fitted to the names the member gives in every capture of the family:
  the family's own with its version widened to any word, `the family's pattern is kept, its version widened to any
  word: narrow it to the versions the member gives`; else the whole name; else a word of the name with a digit, a
  dotted one first, `the pattern cuts word <n> of the name as the version: check it is the firmware's version`. A
  pattern is proposed only where it cuts every name to a level, a token a set can be named by that is not shaped as a
  unit's own, as a serial or a date stamp is, and to one level for them all, as captures of separate units on one
  firmware share it, unless the names differ in a version: in one place, holding a dotted word in each that is no
  unit's own, as `HMC 1.2.3` and `HMC 1.4.0` do. Then each capture's level is cut from its version. Where the names
  differ in a word shaped as a unit's own, even beside a version, none is proposed: `a word of the name the member
  gives may be a unit's own, as a serial is, and is not proposed as the version: write the pattern by hand`. Where they
  differ in a word with a digit that no version explains, as a build number beside a shared version, `the names the
  member gives differ between the captures in a word no dotted version explains, so none is proposed: write the
  pattern by hand`. Where no pattern cuts the names, `no word of the name the member gives reads as
  a version: write the pattern by hand`, and where the member gives no text, `no member the controller answered gives one
  text: write the pattern by hand`. A judgement holds no YAML and replaces nothing, so it is printed `# at:`;
- for a relay the family has no rule for, a rule over its manager's `FirmwareVersion` or an inventory member's
  `Version`, the first whose names a pattern is fitted to as above, with `the pattern takes the whole name as the version:
  cut it shorter where the name holds more` where it takes the whole name; where it answered neither, `no member the
  controller answered names its level: write its rule by hand`; and where the family's
  key has no model and board and none is proposed, `the family's key names no model and board, which the controller's
  rule needs beside it: write them first`, since a key reads a model and a board whenever it reads anything.

An `untagged` capture is proposed into the set it fits: a set that lists captures, of a controller its tree's topology
gives the capture's family, keyed by the image the capture shows, or by none where the family's key reads none, in a
tree whose listed captures each show the capture's own system and chassis model. The model is the one the family's key
reads, or else the `Model` of the first system and chassis. The entry carries the conditions the capture shows on that
tree, as `tyto roost check` reads them (the host is off where every place the tree binds the host's power to is off), and
declares the bodies it breaks, as `tyto roost scaffold` writes one. It is proposed only where the tree takes it, as its
loader holds a set's captures, where the tree holds every relayed controller the capture shows, and where `tyto roost check`
would model the capture listed, on the first bundle at the levels it shows whose set it is listed in: where the rows of
the bundle's sets bind a place the capture does not show, or the capture shows its host booted with the host off, the
proposal is judged, naming the bundle and the refusal. A set that lists a
machine and no capture, the one an `unlinked` gap names, takes the capture as its primary, ahead of the machine, where
the capture is keyed by an image and each machine the set lists shows the capture's system and chassis model: the
fragment replaces the set's `captures`, judged `check the machine was made of it`, and once it is in, `gaps`, the
proposal and `tyto roost compare` all hold the tree to the capture. Where neither the capture nor the set is keyed by an
image, or a machine shows another model or none, it is judged. A capture keyed by an image, at a level of its BMC that
the tree of its model holds no set of, joins that tree as a further level set: the proposal makes
`controllers/bmc/<level>.yaml`, keyed by the image and listing the capture, with the rows of its host's power and image;
adds the level to the topology's `levels`; and makes a bundle at it, each relay at the level the capture shows, its
`components` left out and judged for you to state, as a firmware's version is the capture's own text. The tree
is the one whose listed captures and machines each show the capture's model; the set is proposed only where the tree
holds a set of each relay at that level, takes the entry, and `tyto roost check` would model the capture on the new bundle,
and never in a tree of another model. The set, its level and its bundle are proposed together or not at all. A
capture the proposal lists has its measures bound in the same proposal, in the set it goes in: a measure the set of
another level of the controller binds in a row of that place alone is bound to the signal that row names, which the
two rows share, and one a row of a pattern binds there is judged, for its row to be written by hand. A measure at a
place another bundle that selects the set it would go in binds in a set of its own, as a tree scaffolded before a
relay's measures went in the relay's set binds them in the BMC's, is bound in the set that lists the capture, sharing
that row's signal, or judged where that row is a pattern's or names a signal the tree does not hold, where no set
of the tree lists the capture, or where a set of that bundle lists it: a second row in the shared set would bind the
place twice where `tyto roost check` starts the other bundle. A run over every
capture proposes nothing twice, and each capture reads the roost as what the run proposed before it would leave it: a
second capture's rows, its listing and the room it has are judged against the first's level sets, bundles, rows and
listings, so that what the run proposes, applied together, `tyto roost check` takes. Of two captures whose proposals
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
listed. `--json` prints one object, `{"captures": [{"capture": ..., "gaps": [...], "more": n, "known": n}]}`, where
`more` counts the gaps past the bound that are not listed and `known` the known answers, each left out at 0, and a
capture that cannot be read has no gaps and a `refused` member that says why. The bound is on each class, each keeping
its first gaps, so a capture of many unbound measures still lists its other classes. A measure is listed for each tree
that names the capture and does not bind it.

`gaps` exits 0 when there is no gap to list, 1 when it lists gaps or a capture refused. A roost that holds no captures
prints the line `the roost holds no captures to compare` (`--json` adds an `empty` member with the same words) and exits
0: that is no error, and it is no claim that anything is covered.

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

Each fragment goes in its `file` at its `at` (a JSON Pointer; a list's entries are appended to the list there), replaces
what is at its `replaces`, or is a new file where it says `create`. Put it in by hand, then run `gaps` and `roost
check`. A `# judgement:` line is a call for you to make: a counter's rate, what a state is, which of several members
names the image. A `# needs capability:` line names what a roost cannot state yet; where nothing can be, the fragment
holds no YAML. A value the family states `from: capture` or `manual`, or a key a file states that is no value, is never
proposed again, so change one that differs by hand. A value it states `provisional` or `emulated` is proposed again, as
each is read over every capture of the family, as below: where the captures show the value stated, its `from` alone is
replaced, with `capture` or, for a page size no full page shows and tags no body tests, `manual`; where they show
another, the value is replaced whole. Where the capture's image entry states the value, that is where it is proposed. An
answer whose captured headers have no form tyto knows, as a redacted one, keeps the value the family states of those
headers, and is still replaced whole `from: capture`, since no capture can show a redacted header; the judgement names
each header kept.

An `error-form` proposal is read over every capture of the family that the value stands for (those whose image entry
does not state it, for a value of the defaults), not only the capture it is proposed for, so it is the same whichever
capture `--capture` names. Each capture is read as it verifies with its own waivers, the one proposed for too where the
run is given `--waivers`; a capture that cannot be read so is left out, and the judgement counts it. Its evidence is
each error body the controller gave: its failures in the Redfish form and its answers to the unknown path and to no
credentials. A code or message id prefix is proposed only where every body follows the same one; otherwise the judgement
names each prefix and how many bodies follow it. A message id of another registry than its body's code, as a lead
message a service adds, is left out of the message id prefix and counted. The envelope is judged where any body carries
more than one message, which no envelope the family writes holds, and waits on `error-envelope`; a code or message id of
no registry agrees with no other, so a body of one shows no envelope. At most 64 message ids of a body are read.

The unauthorised answer (`answer-form` and `header-order` at `/defaults/sessions/unauthorized`) is read the same way, over
every capture of the family that takes the default. An answer whose body is broken has no form: it is left out, and the
judgement counts it. A body tyto gives no form (no JSON object, over 4 KiB) is a form of its own, never an empty
body's. Where they all show one form, it is proposed. Where they differ, the default is the form shown by the most
images, not the most captures, and each image whose captures show another form is stated apart, its answer whole, in
the family's entry for the image or in a new entry appended to `images`. Of forms shown by as many images, the one form
that sends no header twice is the default; otherwise the default is judged and nothing is proposed. An image whose own
captures differ is judged and takes the default. Where the captures differ and the family's key reads no image, or one
of them shows no image the key reads, nothing is proposed until it does: `propose the image key first`. A header the
sanitizer redacted in some captures takes the form the others show where they all show the same one and each redaction
stands for a value of its length, and is otherwise left blank; the judgement counts the captures. A `header-order`
proposal keeps the value the family states for each header, and states an image whose captures show another order as
the family's answer in that order, with the `from` the family states it with. A value an image's entry states is
proposed over that image's captures alone. Of captures that show one form, a header whose value is taken from them (not
a length, nor one a `header-order` proposal keeps as the family states it) and that they differ in is proposed from none
of them, and the judgement counts the captures and the values. An answer's first 64 headers are read, and the rest
judged.

The not-found answer (`answer-form` at `/defaults/errors/notFound`) is read the same way, its form and, where that is
not the controller's own, its head told apart together: an image whose captures show another is stated apart by what
differs, its form, its head or both. A controller's own head is stated only where another would stand otherwise: the
defaults' over an image's, or a head the family guesses for the form. A head an image's entry states `from: capture` or
`manual` stands, and is judged. An answer of no form a family states is judged.

The form of the tags (`etag-form`) is read the same way, by what each capture shows evidence of. Its tags are a digest of
their bodies where most of those with a body to test them by are one, or where more than one tag of 8 digits or more is:
that is no chance, and a body the sanitizer rewrote is not the one its tag was made of. They are `seeded`
`from: capture` only where bodies were tested and no tag is a digest, and not `upper` only where one holds a lower-case
letter. A capture that shows nothing of one of these is read as the others of its count of digits that agree with it in
the rest show it, and is left out, and counted, where those differ. The tags of the captures of one form are counted
together, and the judgement gives how many are no digest. Where no capture shows whether they are one, as no tag has a
body to test it by, they are proposed `seeded` but `from: manual`, with the judgement that this is yours to own. A
capture with no tag of hex digits is left out, and counted. An image whose tags differ from the default's only in being
a digest of the path and body, or not, is judged, as a family states neither. A relayed controller's answers and tags
are proposed only where every capture shows one form: a family states others by the BMC's image, which need not be what
they differ by. An image the family has no entry for is given one entry a run: where two proposals state it apart, the
second is judged, `apply that, then propose again`.

A `page-size` is read the same way, off each page of the type, the first or a later one, whose body links to the next:
the size is the members the link's `$skip` steps past the page's own start. It is proposed `from: capture` where some page
shows exactly that many members, and else `from: manual`, with the judgement `no page is seen full, so the size is yours
to own`, as of a log whose pages came back empty. An absolute link is read by its path. The size is judged, with counts,
and not proposed, where a link gives no `$skip` in the collection's own path (a token, as `$skiptoken`), asks by `$top`
for another count, or steps by none or by more than 65536; where a page shows more members than its link steps by; and
where the pages step differently.

A `fingerprint` judgement counts the open answers the marks name no controller of by the shape of their `ETag`, the most common
first: quoted hex of a count of digits the marks state, where the rest of the head does not agree, or that they do not,
hex with no quotes, hex in parts, a weak tag, another text, none, or more than one. It never prints a tag.

An `image-key` is read over every capture of the family too, off one member each of them names its BMC image by, whose
version holds dotted numbers in every capture: the first inventory member, by path, that each capture shows is the BMC's,
related to a manager, or else alone of the dotted version the one manager gives, as a version two parts share tells
neither as the BMC's; else the BMC's one manager that gives a dotted `FirmwareVersion`; and where there is none, the first other inventory member, judged as one that `nothing shows is the
BMC's, check that it is`. An inventory member whose id holds its version is passed over, as it is another at the next
image, and so is a member whose path may name it by an id of the unit's own, unless a role of the family names it. Where
the manager or a member that nothing shows is the BMC's is read, the judgement counts what rules the inventory members
out. Its pattern is fitted to the names they all give, as a relay's is, with the same judgements, or cuts the one dotted
version of a word that holds a stamp of the build beside it, as `4.1.2-20250210`, where the names do not differ. Where no
such member is there, or no pattern fits, the rule is judged with those counts. With it goes the key of each set that
lists a capture of the family, whichever capture is named, since `tyto roost check` refuses a set with no key once the family
has one: its `version` is what the rule cuts from the capture, and where the captures a set lists give several versions
it is judged, since a set is keyed by one.

What is printed of the capture as it holds it is this, and no more: resource paths, as the sanitized capture names them,
in rows, signal names, roles and broken bodies' declarations, a broken body's query with them (a role whose path may
name a part by an id of the unit's own is judged, not printed, and `tyto roost scaffold` writes the same paths); a gauge's
reading and a page size, numbers; JSON pointers to the members a row reads; a relayed controller's level and the line,
channel and version its image key cuts, tokens; collection type names; header names, and the values of those whose form
tyto knows; the member names of the unauthorised answer's body; and the state names and unit label the capture is tagged
with. Names and forms are at most
64 characters. Every other text is a form tyto knows the shape of, as a registry's code or message id (its version
dotted, `1.4.0`, or as a schema's, `v1_4_0`), a type, a severity, a content type, or is left blank, and a number in an
answer's body is 0. A capture read as the `dmtf` baseline gets a new family named for the capture,
`families/<capture>.yaml` on `baseline: dmtf`, with the `tyto capture tag --family` that reads the capture as it. A
capture's name is the roost's own, so no captured value names the family. Every gap is proposed for or judged, so
`--propose` exits 1 when there is a gap and 0 when there is none. The gaps past the bound on a class are counted on a
last line, `# more: <capture> <n> gaps past the bound of their class are not proposed: do what the fragments of that
class say, then propose again`.

[roost: capture.md]: https://github.com/sineferro/roost/blob/main/docs/guides/capture.md
[roost: first-roost.md]: https://github.com/sineferro/roost/blob/main/docs/guides/first-roost.md
[roost: roost.md#limits]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#limits
