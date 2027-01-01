# Design decisions

Why tyto is built the way it is. Each entry states a choice a reader or contributor might question, and the reason for
it. The pages that say what the pieces are come first: [concepts](concepts.md), [architecture](architecture.md),
[the data path](data-path.md), [security](security.md) and [bounds](bounds.md). This page does not repeat them; it
says why they are so. [How it works, and why this way](implementation-notes.md) says how the code keeps these choices,
mechanism by mechanism.

Where a choice shapes work that is planned rather than built, the entry says which part is planned.

## What tyto is for

**tyto exists because hardware is scarce.** Developing a management tool against real machines competes with
everything else that needs those machines, and the wait becomes the bottleneck. tyto takes the machine out of the
loop: a user captures a unit to characterize it, and tyto aims to serve what that roost models, simulated or with the
controller run from its own firmware image under emulation, as often as a test needs it.

**The aim is fidelity to one machine, not to a standard.** A mockup server serves a tree of documents and a generic emulator
serves a well-behaved service; a tool tested only against those learns nothing about the machine it will meet. tyto
serves what a roost states a particular controller does: its status codes, headers, error bodies, refusals, relays, session
limits and timing. See [the characterization lens](concepts.md#the-characterization-lens).

**Captured defects are reproduced, never repaired.** A dangling link, a wrong type or an inconsistent format that a
capture holds is one that a tool has to cope with, so tyto serves it.

**A run says what it invented.** A simulator that fills gaps silently misleads the tool it tests. Every value a run
serves that did not come from a capture is listed in the operator status, with a word for where it came from
(`capture`, `manual`, `emulated` or `provisional`; see [roost's glossary][roost: glossary.md]). A result is worth what
that list says it is worth. See [run validity](concepts.md#run-validity).

**tyto never claims real-hardware fidelity.** Its own development was checked against emulated controllers and
synthetic data, and its gates run on artificial machines and prove the engine. Whether a site's machine is served as
its captures show is for that site to check, by running against the roost that holds it. See
[two kinds of proof](concepts.md#two-kinds-of-proof).

**What tyto lacks is tyto's to say.** roost holds a file to its form and to what is possible, and never asks whether tyto can do
it ([why][roost: design-decisions.md]). So each table of what is played, driven or computed is here, once, beside the code
that does it: `tyto roost check` and a start read the same one, and what they refuse they name by file and pointer. A new chip
is added here alone.

## Data over code

**Differences between machines are data.** Redfish facts live in tyto's code and in roost's `dmtf` baseline; machine facts
(resource ids, relay prefixes, member names, header and ETag forms, key formats, levels) live in configuration with
generic defaults; anything tied to a named product, controller family or site lives only in a roost. A branch per
vendor grows with every product and is proved only on that product; a parameter is checked once, on every machine. See
[three layers](concepts.md#three-layers).

**Behaviour arrives as capabilities.** A capability is named for what it does, never for who does it. It is off unless
a platform tree names it, and it takes parameters. When two machines differ in a behaviour, they differ in a
parameter; when no parameter can say the difference, the capability is widened or a new one added. Each capability is
proved on an artificial machine in the test roost. See [capabilities][roost: capabilities.md] and
[add a capability](guides/add-a-capability.md).

**tyto's tests ask the machine under test.** A test reads the values it expects from the machine file or the family,
and never writes a real product's literals. A test that writes them proves one product and leaks it into a public
tree.

**Firmware goes live only on the reset that realises it.** A partly activated machine is a real state, and a level can change
the tree and not only versions: each level is served from its own capture, never by patching documents. tyto compares no
version strings, as they carry no order it could rely on; the platform tree lists the levels in theirs.

**Model only what something reads or changes.** A property is bound to the machine model when a client reads it as
state or a behaviour changes it; everything else is served as captured. A full model of every resource would be guessed,
and a guess is worse than the captured bytes.

## Roosts

**tyto runs against any number of roosts.** A site keeps its own, usually private; tyto is public and has one artificial roost
for its tests, `testing/roost/`. What a roost is and why its files are as they are is [roost's to say][roost:
design-decisions.md]. See [roosts](concepts.md#roosts) and [your first roost][roost: first-roost.md].

**One admission for serve and check.** `tyto serve`, `tyto roost check` and `tyto roost gaps --propose` run the same
start, so a roost that checks is a roost that serves, and every refusal a node could make at start is found before a
test run. See
[how a start is admitted](reference/roost-check.md#how-a-start-is-admitted).

## The threat model and bounds

**A BMC malfunctions; it is not an adversary.** A broken BMC sends huge or endless bodies, malformed JSON, links that
loop or nothing at all. tyto defends against that fully. Defending against a hostile one costs far
more than the realistic risk, and the roost and the operator are trusted anyway. See [the threat model](security.md#threat-model).

**Every input is bounded, by count and by bytes.** A count cap alone is not enough: a chain of large items under the
count can still exhaust memory. Each bound, its value and what happens past it are in [bounds](bounds.md).

**One parse path per format.** Every format tyto reads has one definition, one bounded reader and one writer. A second
reader, however small, is an unbounded path waiting to be used.

**Errors use fixed words.** An error that quotes what a BMC sent carries a real value into logs and bug reports. Errors
are matched with `errors.Is` and say what went wrong, never with what.

**A run removes only what it made.** Cleanup that removes parents it saw missing can remove what another run, or the
operator, put there.

**The tool under test is not an attacker either.** A served node's clients are not treated as hostile; what is
guarded is the operator API, below.

## Data tools apart

**The data tools are a project of their own.** Whoever captures a unit needs neither a simulator nor its dependencies,
and a roost outlives any one release of either. So the capture, record and sanitize tools, and the readers of captures
and roosts, are [roost](https://github.com/sineferro/roost)'s, and tyto imports them. [Its design
decisions][roost: design-decisions.md] say why raw data stays on the machine, how the marker works, and why a roost's
files are plain data, read strictly.

**One reader for each format.** tyto never parses a capture or a roost its own way. Its commands `capture` and `record` are
roost's, under tyto's name.

## Machine, controllers and surfaces

**The machine holds the truth.** Power, resets, boot settings, firmware and keys live in one machine model, the single
source of truth. Every surface shows the same machine, and a new surface adds a view, not a second copy of the state.
See [layers](architecture.md#layers).

**Controllers hold what they accepted; surfaces own no part of the machine.** A controller holds its own identity,
readiness, sessions and the settings it accepted until the machine consumes them. A surface translates one protocol and
holds only its own life and, while stale, the copy it answers from. A write goes from the surface to its controller
only, and only a controller acts on the machine, so readiness,
lockdown and session limits always apply. An update is judged twice for that: as it is asked for, and once its image has come,
which may be much later.

**A controller's power is the machine's.** When the machine loses AC, its controllers go dark with it, sessions
included.

**A limit is judged once, in the machine.** Whether a signal is past one, with its hysteresis, is a key of the machine, and logs,
events, healths and the sensors of every surface go by that key. Were each to compare the reading with a number of its own, they
would disagree at the edge. What the key does in turn, a throttled GPU or a computer that loses its power, is a rule of the
hardware file.

**The metal goes on by itself.** Where a platform has physics, the machine steps them once at each tick, before it samples its
signals, and what the model says goes through the same sampler as any other reading, so holds, freezes, offsets, limits, logs and
healths need to know nothing of it. The equations are updraft's, put to the file's signals by its package `device`, and the
numbers the platform's; the machine has the time and what has power. A step goes by what the last second left, so nothing is
solved in a circle. There is no coarser step for a clock that is moved far: it would come to other numbers than waiting does, and
it is not needed ([bounds.md](bounds.md#the-operator-api)).

**A capture stands until something changes.** A model at rest never reads quite what was captured. Were it to speak at once, a node
would contradict its own capture before anyone had touched it; were it to be bent to the capture, its later answers would be wrong. So
the machine keeps the captured readings while everything is as it was, and starts each part at the temperature captured. Fans that go
by a temperature which no capture shows would be such a change by themselves, so the start looks for the rest that they and the parts
come to together.

**A physical act is not a request.** The operator's button, AC cycle and reseat apply with their physical effect,
which may be none (a button with AC off does nothing); a controller's request goes through the machine's guards and
can be refused. A person at the machine is not asked for permission. A controller that says a cycle is done which a guard
kept says so by its set; the machine alone settles that the guard is all that keeps it, for every surface.

**A broken switch takes the host's way, and not the parts.** What carries a part and what the host reaches it through are two
matters: the hardware file says the first, the PCI layout the second. So a part behind a switch that is out keeps its power
and is present to a controller, and loses its link. The machine works this out from the layout, and tells a guest that starts
what of its layout is gone, by the same rule. The two can still differ. A guest keeps the layout that it was opened with when the
machine moves to a level with another, and what it found of that until QEMU next starts for it. It loses a device whole when the
device's function 0 is out, where the machine has the other functions still. And a part in the layouts of two computers has its
link while either has a way to it, though the guest of one may have none.

**Replay and model are two starts of one node.** A replayed node serves its capture as it is, with no machine behind
it. A modelled node starts in the state its capture shows, settled in virtual time, and a capture no settled state
matches is refused. The links behind a broken switch are the exception: a capture that shows a switch out, or its link at no
lanes, and a card behind it at 16 is started, and the node shows the card at 0. A BMC may tell the width that it last read, and
that is no reason to refuse the rest. The 16 is what the card's link is set to, and shows once the switch is mended. Both run
the same controllers and surfaces, so what a capture answers is served the same way whichever start it takes, and a capture can
be served before anyone has written a platform tree for it.

**An open default over IPMI follows what BMCs do.** Where the behaviour of a BMC over IPMI is open, the default is what a
public open-source implementation does, read from its source, and not what the specification asks: the aim is what BMCs do,
misbehaviour included. Any other behaviour, the specification's too, is a key of the family.

**A restore is all or nothing.** Every part of a snapshot is checked before anything changes, so a refused restore
leaves the node as it was and a test never runs on half a state.

**A guest reads its machine over a virtio-serial port.** Tests pull the network and hang the BMC, and neither may freeze what
an operating system sees of its own hardware. QEMU's guest agent would have to be pushed to from outside, vsock needs a kernel
module on the host, fw_cfg does not change while a guest runs, and a disk would be a drive that the BMC does not list.

**An order from a device in the computer is an act of the machine.** A management card can reset the computer that it is in, and
has no word in what else the machine does. So where another program orders a reset, or a boot, the machine is asked for the reset:
it counts it, runs its POST again, and refuses it where it would refuse one. Only what the guest then starts from is the VM's own
affair. A hold is told to nobody, as a computer with nothing running is on all the same. The program answers and tyto asks, so
that one which is not there, or begins anew, costs the node nothing. One thing tyto tells: that the machine lost its AC, as the
device has its power from there and nobody else would know. An order for a computer that is off is dropped, not kept: a machine
with no power hears nothing.

**A cloud's metadata address is closed to a guest unless its user opens it.** Nobody who boots an image under a simulator means to
hand it the credentials of the machine below, and nobody would notice that it had them. So the safe state is the one that needs no
setting, and where the QEMU at hand cannot give it, the log says so rather than that a working setup stops. QEMU connects to a
unix socket anew for each connection of the guest to a service there. So it starts no program, which its sandbox denies, and what
answers is an ordinary HTTP server, tyto's or yours.

**Divergence is the model differing from the hardware.** Where tyto answers otherwise than the real platform would, the
platform tree states it in `divergences.yaml`, and a run lists it. A gap that is stated is a gap a test can account
for.

**Desync is hardware behaviour, held apart from truth.** A controller may report a write as done and then drop or
defer its effect, and one surface may be down or stale while another answers. tyto models these as capabilities:
the controller holds what it believes and reports, each surface its own life and staleness, and the machine the truth,
with status showing both. A surface owns no state of the machine's: its life and the copy a stale one answers from are
its own, and the machine, its controllers and its other surfaces carry on beneath it.

**Faults are observable outcomes, armed by act.** A fault is stated as what a client sees, in the form that machine
gives, and armed through the operator API, with no cause behind it. Protocol faults and firmware-update outcomes work
this way; refused operations are planned in the same shape. A cause-free fault can later be produced by a
higher-fidelity layer for a real reason, and the test that arms it does not change.

## The fidelity ladder

**One set of scenarios across levels of fidelity.** tyto serves a simulated node, and is built so that a layer
can be swapped for an emulated one under the same scenarios, as the host can be (`serve --vm` runs it as a virtual
machine) and the controller can be (`serve --emulate` runs its firmware image under emulation). A cheap simulated run
gives speed and fault injection; an emulated run gives depth; the same test reads both.

**So faults and behaviours never hook into the simulated controller.** They are roost data and operator acts. A hook
into simulator internals would hold only for the simulator; an act holds for any layer that answers it.

**No level tells how fast hardware is.** What a run shows of speed is the speed of the computer it runs on. Performance is
tested on real hardware, and tyto does not say how near any level comes to it.

**A run says what stood in for the machine.** Whichever layer serves, the status lists each value that did not come
from a capture, with its `from` word, so a result is read with its stand-ins in view.

## Determinism

**No logic reads the wall clock.** Time comes through the `clock` package. A test drives a `clock.Driven` and advances
it only once the code under test is waiting, so tests wait on events, never on time, and do not flake. The
`testing/synctest` bubble is used only to bound timers that cannot take an injected clock.

**No `math/rand`.** Every draw is keyed: noise, session tokens and fault probabilities by an HMAC over the node's
seed and what is drawn, replica identities over the deployment id. The same seed repeats the same draws. A node given
none draws its own, and status reports it; `--seed` gives it on the command line. Giving one in a scenario is planned.

**A node's addresses move together.** Software finds a card's second port or its GUID by counting from the first, so the
addresses of one maker's prefix all move by one distance in a node of a deployment, and in a part that is replaced. The unit is
the whole machine, not the card: it needs no guess of which addresses are one card's, and two nodes meet no more often than if
each address were drawn by itself. Where a move would meet an earlier node, the next one is tried.

**Scattered addresses are numbered in a row by tyto, not by the sanitizer.** A sanitizer that kept distances would tell which
addresses are of one card, so it draws each by itself. tyto makes machines up, and has the rows of the platform to say which
addresses are one part's. It numbers those in a row where it draws them, and leaves a capture that is served as it is alone. Whether
they are scattered is judged by the capture and never by a snapshot, so a restore cannot change the rule.

**What a node is to have by key is worked out first.** The numbers that `--identity` states, those that follow and those in a
row are one list by the machine's keys. The capture's texts are then swapped by it, which reaches the places that no row binds, and
the machine starts with it, which reaches a number that a text cannot tell, as the part number that eight cards share.

**A number that no part has is the machine's once it is changed.** `machine-identity` could have laid a pin on the page of a BMC's
interface, but a pin changes one answer of Redfish. The machine holds the number instead, so a snapshot, the
events and a loss of AC treat it as a part's, and IPMI and a guest's network card show it. It holds it by each place that shows
it, as another bundle may show it at some of them alone. The number of a part has one owner, the part: a place without a row that
shows it reads it there, and holds no copy that a replacement could leave behind. The numbers are those that `--count` finds, but
not all their places: `--count` rewrites texts, and so a serial number inside a longer one, which here is none. Which kind of
number a place has is told by its member first, as a serial number may read as an address. A number is held only from the first
change on: a machine whose numbers nobody changed has the state that it always had. A replacement and a change share one rule for
the addresses that follow a stated one.

**What a machine started with is fixed at its first boot.** A number given to new hardware is part of setting it up, and one given
later is a change that a tool may have to notice. tyto cannot tell them apart by the call, so the first POST does. The machine
keeps the numbers of its start beside its state, and no key tells them: a client sees what the hardware has. A restored
snapshot that says nothing of it has booted, as the machines of older snapshots mostly had.

**An emulated controller takes its numbers from its board, and never while it runs.** A real board tells its firmware an address by
the network card and the boot environment, so tyto does the same and writes no request to the firmware. It asks the machine for the
addresses at each start, and compares them with those of the last one, so what waits is never kept as a state that could go astray. A
change does not start the firmware again: a test that gives three numbers wants one start, at a time of its choosing. A number that the
board has no place for is refused and not held, since the machine would tell one and the firmware another for good.

**A new BMC is the old one emptied.** `machine-replace` of a controller could have ended the node's life and begun another, which
starts with nothing by itself. But the act is one of a schedule too, which the clock carries out with the node's lock held, and the
computers and the other controllers have to go on. So the controller stays and each of its stores is set to what it was
made with, while no request is in it. The danger is a store that is forgotten: a test holds the list of the controller's fields, with
what a new one has of each, and fails for a field that is not in it.

**A controller may have numbers that no row binds.** Any other part is told from the one before by its serial number, so without a
row for it a replacement would show nowhere, and is refused. A new controller shows in what it lacks. Its serial number is then held
by the machine alone, and its MAC addresses are found by where they are, at the resources of its manager. The rest of what those show
is the board's.

**Real clients get real time.** A virtual clock suits a scripted driver that triggers each step. A client with its own
wall-clock timeouts runs against the wall or a scaled clock (`clock-scale`), since advancing virtual time under it would
test timeouts it never set.

## Scenarios

**Scenarios are plain data.** A scenario has steps, checks on the answers, saved values and placeholders from a closed
set of whole names; nothing in it is evaluated. A file that can only be substituted can be bounded, checked by
`tyto roost check` before it runs, and read by someone who does not know tyto's code. See
[write a scenario](guides/scenarios.md).

**A failure reports fixed words and indexes.** A failed scenario names the step and check, never the value it saw,
since that value may be real data from a site roost.

**A scenario names what it needs.** It runs on each machine that offers all of it, so one scenario covers every machine
it fits, and a machine that lacks a capability is skipped by data, not by name.

**Gates are tyto run against a roost.** A gate case is carried by Go tests or by scenarios, one carrier per case. The
same case lines run against the test roost or a site's roost; a case a roost has no scenarios for is pending, never
passed. So no real machine's behaviour is written into tyto's tests, and a site proves its machines with the gates tyto
proves itself with.

**Client tools are pinned and kept out of the release.** Scenarios drive real client libraries and tools (gofish,
redfishtool) at pinned versions, as a tool under test would. Test code alone uses them; the release binary never links
them. `ipmitool` is the exception: CI runs the distribution's package, and elsewhere its test is skipped where there is none.

**Scenario data stays servable.** Machine state, acts and timing stay declarative in the roost, never in Go test code,
so a scenario can be loaded into `tyto serve` as a ready-made mock: `serve --scenario` starts it and preloads its
`schedule` of acts.

## The operator API

**It is a separate listener, out of the tool's reach.** The operator API changes what the node answers, so a tool that could
reach it could change the test that judges it. It binds loopback by default, or a unix socket, takes a token from
`TYTO_ADMIN_TOKEN` or a file, which is made if it is not there (or, where neither is given and the listener is private, one
drawn and told on standard output), and the run's status reports when it is exposed. It speaks plain HTTP unless it is given a
certificate. The files of its certificate, key and token are read again as they are used, since a restart to change one would
cut the power of the simulated machine. See [the operator API](guides/operator.md).

**A token may do everything, or only read.** There are these two and no users or roles: whoever needs more puts a proxy before
the API. A call is open to a reader's token only where the table of calls says so, so that a new one is the admin's until
someone has looked at what its answer can hold. A read that has secrets by its nature, as a snapshot, is the admin's alone. In
one that is of use without them they are left out for a reader: the seed, from which the tokens of sessions are drawn, and
values that a client can have written as passwords.

**Operator state is reported, not hidden.** Status lists the pins in force, and the request list marks each answer a
pin or a fault changed. Pins are never saved in a snapshot, so a restored state is the machine's, not the last test's
overrides.

**A question in GraphQL reads what the plain calls read.** The schema has the types of `machine`, `machine/structure`,
`machine/presentation` and `alarms`, under their names, and a key of the state is asked for by its text: a field for each would be a
second list of keys to keep. The schema has one type, `Machine`, at its root, so another server can have it below a machine
of its own. The node makes the structure for each question, and the presentation for one that asks for it, and holds neither,
as with the plain calls. A question is measured as it is walked and refused whole past a limit, since half an answer reads as
a machine with fewer parts.

**The numbers of the hardware are beside the presentation, and in no digest.** A digest says that one reading serves for every
machine of the kind, and a serial number is one machine's. So what is hashed holds no number, no baseline and nothing of what is
out, and a node that is asked for a digest does not look for the numbers of its capture.

**Its contract is generated.** The OpenAPI document is generated from the routes the server runs, and pinned by a
golden test, so it cannot drift from the code. Bodies are decoded strictly, under a size cap. A 400, a 409 and a 503 say why in
one word of a fixed list, so that a client can tell causes apart, and the word never quotes the request; every other refusal is a
status alone, but for those of a question in GraphQL, whose clients read `errors`. See
[the reference](reference/operator-api.json).

## Testing

**Tests come first, and fail on an assertion before the code exists.** A test that fails only to compile proves
nothing about the behaviour.

**Each behaviour has a test that fails when it breaks.** A positive test, a negative one, or both where each catches
what the other misses. A test that restates the code, or only mirrors its partner, earns no place.

**Unit tests sit beside their code; composition tests apart.** `x_test.go` tests `x.go`, and
`x_<aspect>_test.go` one side of it where one file would be too long. A package's end-to-end and composition tests live in a test-only `<package>/e2e`, named for the behaviour they pin, such as `node/e2e` and
`controller/e2e`. A test never keeps its own copy of a rule another package owns; it uses that package's code.

**Fixtures apply exactly the tool's rules.** A fixture builder that copies a rule drifts from it and then lies. The
capture directories that tyto's tests serve are what the capture command writes when it runs, in the test process, against
a synthetic BMC.

**The release build carries no test hooks.** Hooks compile in only under the `testhooks` tag. Tests run with the tag;
the tests of what only the release build does run without it, because the release binary is the untagged one.

**Fuzz what reads untrusted bytes.** Native fuzz targets cover the parsers, decoders and guards that read BMC output,
roosts, captures or user input, seeded from their table cases; their findings stay as seeds. Tools that read only the
repository's own files are not fuzzed.

**A flaky test is a bug.** It is fixed and proved over hundreds of runs, never rerun until green.

See [development](development.md) for how these run.

## Dependencies and interfaces

**The standard library first, then the de facto library for the job.** Cobra for the command line, the de facto YAML library
under tyto's strict reader, an OpenAPI framework for the operator API, a GraphQL library for its questions, `os.Root` for
confined file access. A dependency is less code to own. Custom code needs a stated reason, and the few there are say so in
their package comment: libhootl's `wire` exists because `net/http` canonicalises headers that tyto must replay byte for byte.

**The release binary links a fixed list of modules.** A test holds it to `scripts/release-modules.txt`, so a test-only
dependency cannot reach the release by accident.

**tyto's interfaces are the command line, the operator API and the roost format.** Each is versioned on its own.
A change one cannot absorb takes a new version and a migration path; none is promised forever. The Go packages carry
none, so they can be reshaped for readers without a deprecation cycle. That goes for `nodeapi` and `inventory` too, which
[parliament](https://github.com/sineferro/parliament) imports: it names the release that it takes, and follows a change as it
moves to the next. What holds of the formats and of the commands that come from roost is in
[roost's page on compatibility][roost: compatibility.md].

## Unix only

tyto builds for Linux, macOS and the BSDs, and only for them. It relies on unix mechanisms throughout: owner-only file
modes for what holds a secret, process groups to stop a client tool and everything it started, and unix-domain sockets
for the operator listener. One family of systems keeps each of those exact, with no second code path to test.

[roost: capabilities.md]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md
[roost: compatibility.md]: https://github.com/sineferro/roost/blob/main/docs/compatibility.md
[roost: design-decisions.md]: https://github.com/sineferro/roost/blob/main/docs/design-decisions.md
[roost: first-roost.md]: https://github.com/sineferro/roost/blob/main/docs/guides/first-roost.md
[roost: glossary.md]: https://github.com/sineferro/roost/blob/main/docs/reference/glossary.md
