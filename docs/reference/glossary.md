# Glossary

The terms tyto's docs, flags and errors use, in alphabetical order. [roost.md](roost.md) gives the files and keys
behind the roost terms.

**Act.** A write of the operator API, any but the restore, named by its operation id (`machine-button`,
`clock-advance`): what a scenario's operator step makes of the node rather than send it a Redfish request, such as
pressing the power button, staging firmware, adding a protocol fault, pinning a value or advancing the clock.

**Answer style.** One entry of a machine's `styles`: how one controller writes its answers (encoding, ETag, content
type, headers). A resource names its style by `style`.

**Baseline.** One of tyto's own families, built into the binary, that a roost's family overlays. Today there is one,
`dmtf`: a plain Redfish service.

**Binding.** The link between a value a body shows and the machine state it comes from, so the value moves as the
machine does. Bindings are generated from the capture and the platform tree; a stated row adds one by hand.

**BMC.** The baseboard management controller: the controller a tool under test talks to. In a topology it is the
controller with the id `bmc`.

**Bundle.** One combination of firmware in a platform tree: a level for every controller and a version for each
component firmware. A node runs one bundle at a time; a scenario's `bundle` step moves it to another.

**Capability.** A generic behaviour a controller set switches on by name and parameterises, such as `reset` or
`virtual-media`. Capabilities are named for what they do, never for a vendor. See [capabilities.md](capabilities.md).

**Capture.** What tyto's capture command read from a real BMC: its resources and its answers to probes, in a capture
directory. A capture is raw until it is sanitized.

**Captures.** The `captures` key of an exposed controller's set: one to sixteen captures, each a roost machine or a
sanitized capture, the first the primary, whose templates the set takes. Each has the switches the machine was on in,
the levels of the controllers it relays, and may be tagged with the host's power, named states and a unit.

**Case id.** The id of a gate case, `T-<SUITE>-<number>`. It names a subtest, or a case line that names the scenarios
carrying it, in a gates file under `testing/gates/`. A new case takes the next free number in its suite.

**Characterization.** Writing down, as data, how one real machine and its controllers behave: the family, the platform
tree, the machine and the scenarios. tyto serves what was characterized, and reports what was not.

**Condition.** What a capture a set lists shows: the levels of the controllers it relays, the host's power, the named
states of its tree's `states.yaml` and its unit. No two captures of a set show the same conditions, but a machine and a
sanitized capture may: a machine made of a capture is listed beside it.

**Controller.** A management controller of a machine, named in the topology: the BMC, or one behind it.

**Controller set.** One controller's data at one level, in `controllers/<controller>/<level>.yaml`: its key, where its
templates come from, its capabilities and its stated rows.

**Counter.** A signal whose `from` is `counter(rate)`: a count that climbs while its part can be read, and that the
hardware model's counter table resets on the events it names.

**Divergence.** A stated difference between what the platform serves and the hardware, listed in the tree's
`divergences.yaml`. A tree with one offers the need `divergences`.

**Exposed controller.** A controller reachable on a network, such as the BMC. A controller exposed on none is reached
only through a join.

**Family.** How one controller family answers, as data: a baseline overlay with defaults and per-image profiles, the
roles of its resources, the rule its platform key is read by, the marks that tell its controllers apart, and the
sanitizer rule files its captures apply. A family file lives in a roost's `families/`.

**Feature.** Something a machine's shape gives a scenario to need, derived rather than declared: `relay`, `relays`,
`ports`, `sensors`, `metric-report`, `host-off` and `divergences`.

**Firmware steps.** A platform tree's optional `firmware-steps.yaml`: which bundle the `level` act may move a node to
from which, and which firmware updates a controller takes. With none, every bundle may follow every other and every
update is taken.

**Fingerprint.** The marks (ETag digits, charset, `Pragma`, a bare answer) that tell which controller made an answer.

**Gap.** Something a sanitized capture shows that the roost does not yet say, such as an answer form the family does
not state or a measure no stated row binds. `tyto roost gaps` lists them by class and place, never by value.

**Gate.** A run of the cases a gates file lists, Go tests and scenarios alike, judged by exit code:
`make gate GATES=<file>`, or `make gate ROOST=<dir> GATES=<file>` for the case lines on another roost.

**Hardware model.** A platform tree's `hardware.yaml`: the machine's computers and components, its power graph,
signals, counter table, links, machine faults, wiring, firmware rules, statechart and hosts.

**Host.** A computer's operating side: its POST states, the state that completes its boot, how its OS answers a
graceful request, and how long it takes to power on or off.

**Host fault.** A fault of a host's boot the operator arms with `machine-host-fault`: a POST that hangs, staged settings
left unread, a boot override ignored once, or no device to boot.

**Identity class.** The class of an identifying value, such as `serial`, `mac` or `secret`. The sanitizer replaces a
value with a stand-in of its class; a machine's `identity` lists its values by class.

**Image.** The BMC firmware image a capture shows, named in parts: its line and channel where the family's pattern names
them, and always its version. A controller set's key is the image, and a family's `images` give a profile for each.

**Join.** How an exposed controller reaches one behind it: in mode `redirect`, the exposed controller relays a path to
the joined one, which answers once the host has booted or always, as its readiness says.

**Level.** A controller's firmware level, named in the topology oldest first.

**Load ladder.** The steps a controller whose set has `load` climbs as its load rises: slower answers, refusals,
connections taken and left silent, then a last state that recovers by itself or stays stuck until a reset.

**Machine.** A roost's `machines/<name>.yaml`: the resources a BMC serves and how it answers, as plain data. A test
builds its fixture from it, and a set's captures name it as a capture its tree models.

**Machine fault.** A fault of the hardware the operator sets on a modelled node: a signal held, frozen or offset, a
part removed or seated badly, a link set narrower or down, or a part's condition (`warning` or `critical`, not to be
confused with a capture's condition). The hardware model's `faults` says what a reseat under power leaves and which
events end a condition.

**Marker.** The `UNSANITIZED` file in a directory of raw output. Serve refuses a marked directory, and only a clean
sanitize removes the marker.

**Need.** A capability or feature a scenario requires of a machine. A scenario runs on every machine that offers all
of its needs and has all of its roles.

**Node.** The simulated managed node `tyto serve` starts: a Redfish endpoint answering as the machine's controllers do,
and an operator listener beside it.

**Offer.** What a machine gives a scenario to need: the capabilities its platform tree switches on and the features
its shape has.

**Operator API.** The listener beside a node that a test or an operator drives: status, pins, faults and the
machine's physical acts.

**Pin.** A value the operator fixes on a node, which the node then serves whatever the machine does.

**Placeholder.** A whole name in braces in a scenario: `{root}`, `{item}`, a role, a parameter of `with`, or `{$name}`
for a value a step saved. It is replaced, never evaluated.

**Platform tree.** A roost's `platforms/<tree>/`: the topology, bundles, hardware model, divergences and
controller sets that let tyto model one kind of machine.

**Primary capture.** The first capture a set lists: the one a start that names no capture serves, and the one the run's
validity and a joined controller's templates follow.

**Profile.** How one controller level answers what its capture does not show: errors, queries, sessions, writes,
bodies, listener bounds and relays. Each value records where it came from, a `from` word: `capture`, `manual`,
`emulated` or `provisional`. The operator status lists the values in use that did not come from a capture, never one
that did.

- `capture`: tyto read the value from a capture of the machine. It is the only word tyto gives a behaviour.
- `manual`: the author wrote it in, from a manual or from watching a machine. tyto treats it as it treats `emulated`.
- `emulated`: the author wrote it in, as a stand-in for what a machine does. It is a label for the author; no code
  gives it a behaviour of its own.
- `provisional`: nothing the roost holds says what the machine does, so tyto chose a default. The status lists it as a
  value to read before trusting a result.

**Proposal.** The YAML `tyto roost gaps --propose` prints to close a gap, with the file and pointer it belongs at. It is
printed, never written.

**Raw.** Output that may hold real names, addresses, serials or secrets: a capture or trace before it is sanitized, an
identity map, a sanitizer key. Raw output carries the marker and is never served.

**Readiness.** When a joined controller answers: `host-boot-complete`, once the host has booted, or `always`.

**Region.** A part of a computer's or component's state in the statechart: `power`, `boot-progress` or
`firmware-activation`.

**Relay.** A controller the BMC reaches through a join and whose tree it serves. A family relaying one controller
offers `relay`; one relaying more offers `relays`.

**Role.** A name a family gives a resource path, such as `system`. Scenarios and key rules name resources by role, so
one scenario runs on machines whose paths differ.

**Roost.** A directory of one site's characterization data: families, platform trees, machines, scenarios and
sanitizer rule files, beside its captures. `tyto roost init` makes one and `tyto roost check` checks it.

**Rule file.** A sanitizer rule file. tyto ships `base`; a roost's files in `sanitizer/` may only add `replace` rules,
so they only make sanitizing stricter.

**Run validity.** The part of a node's status that says how much of what it served was characterized and how much was
a stand-in, each row naming its controller.

**Sanitize.** Replace every identifying value in a capture or trace with a stand-in of its class, and report what was
replaced by location, class, length and shape, never by value.

**Scenario.** A roost's `scenarios/<name>.yaml`: plain-data steps (sessions, client runs, acts, waits, bundle moves)
run against every machine that has what it needs.

**Stale.** A state of a surface, which answers every read from a copy of its controller's state taken as it went stale.
A write through it is taken by the machine, and a read shows the old value until the surface catches up.

**Stall.** An update the operator holds in one of its phases with `update-stall`, until a clear lets it go on.

**Stated row.** A hand-written binding in a set's `stated` list, which wins over a generated row at the same place.

**Statechart.** The states and events of each computer and component: its regions, its parent, what it does with each
parent event, and its guards.

**Stub BMC.** tyto's scripted test BMC: an HTTPS server that answers from a mockup tree and from rules, and records
what it was asked, for tests that need a BMC and no hardware.

**Surface.** One protocol's view of a controller, Redfish the first and IPMI over LAN the second. It shows its
controller's belief and carries the requests that change the machine through that controller.

**Surface life.** The states a surface can be in, up, stuck, crashed, restarting or stale, and what moves it between
them: the operator's `surface-set`, the triggers of a controller set's `surface-life`, and its load ladder.

**Switch.** A named variant of a roost machine. A resource, failure or edit with a `when` condition is there only while
its switches are on, or off after a `!`.

**Symptom.** What the operator arms on an attested part with `attestation-arm`: measurements unlike the reference
(`mismatch`), no certificate (`missing-certificate`), or the recovery image (`recovery`).

**Templates.** The captured answers a controller set is served from: its own capture, the capture of the controller
that relays it, or a stand-in set's.

**Test CA.** The certificate authority `serve --test-ca` re-signs attested parts under, its root drawn from the
deployment's id alone. Anyone who knows the id can draw its keys, so it is for tests only.

**Test roost.** tyto's own roost, `testing/roost/`, whose families, trees, machines and scenarios are synthetic. A new
behaviour is proved on an artificial machine there.

**Topology.** A platform tree's `topology.yaml`: its controllers, their levels and networks, and the joins between
them.

**Unit.** An opaque lower-case label on a capture a set lists, naming the chassis it was taken from, so that captures of
one chassis can be told as such. A capture records its own with `--unit`, and a roost entry that names another is
refused. It is never a serial, an asset tag, a host name or an address.

**Wiring.** What each controller of a tree can reach in its hardware: the sensors it reads, the computer it powers,
the components it flashes, and how long it boots.
