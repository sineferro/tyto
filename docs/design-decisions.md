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

**Captured defects are reproduced, never repaired.** A dangling link, a wrong type or an inconsistent format is what
the tool under test will meet on the real unit, so it is what tyto serves.

**A run says what it invented.** A simulator that fills gaps silently misleads the tool it tests. Every value a run
serves that did not come from a capture is listed in the operator status, with a word for where it came from
(`capture`, `manual`, `emulated` or `provisional`; see the [glossary](reference/glossary.md)). A result is worth what
that list says it is worth. See [run validity](concepts.md#run-validity).

**tyto never claims real-hardware fidelity.** Its own development was checked against emulated controllers and
synthetic data, and its gates run on artificial machines and prove the engine. Whether a site's machine is served as
its captures show is for that site to check, by running against the roost that holds it. See
[two kinds of proof](concepts.md#two-kinds-of-proof).

## Data over code

**Differences between machines are data.** Redfish facts live in tyto's code and its `dmtf` baseline; machine facts
(resource ids, relay prefixes, member names, header and ETag forms, key formats, levels) live in configuration with
generic defaults; anything tied to a named product, controller family or site lives only in a roost. A branch per
vendor grows with every product and is proved only on that product; a parameter is checked once, on every machine. See
[three layers](concepts.md#three-layers).

**Behaviour arrives as capabilities.** A capability is named for what it does, never for who does it. It is off unless
a platform tree names it, and it takes parameters. When two machines differ in a behaviour, they differ in a
parameter; when no parameter can say the difference, the capability is widened or a new one added. Each capability is
proved on an artificial machine in the test roost. See [capabilities](reference/capabilities.md) and
[add a capability](guides/add-a-capability.md).

**Families layer over a baseline.** A family names the baseline it starts from and declares only how it differs. So a
family file stays short, and a new standard behaviour reaches every family through the baseline.

**tyto's tests ask the machine under test.** A test reads the values it expects from the machine file or the family,
and never writes a real product's literals. A test that writes them proves one product and leaks it into a public
tree.

**A firmware level can change the tree, not only versions.** Each controller level has its own capture, and a bundle
selects one level per controller; it never patches documents. Firmware goes live only on the reset that realises it,
and a partly activated machine is a real state. A platform tree lists each controller's levels in order: tyto never
compares version strings, since a version string carries no order tyto could rely on.

**Model only what something reads or changes.** A property is bound to the machine model when a client reads it as
state or a behaviour changes it; everything else is served as captured. A full model of every resource would be guessed,
and a guess is worse than the captured bytes.

## Roosts

**A roost is a kind of repository, not one repository.** Characterization data from real units is a site's own and
usually private; tyto is public. So the data lives beside its captures in a roost the site keeps, and tyto creates,
checks and runs against any number of them. tyto's own artificial roost, `testing/roost/`, is one of them. See
[roosts](concepts.md#roosts) and [your first roost](guides/first-roost.md).

**The roost format is versioned.** Roosts outlive tyto releases, so tyto aims for a roost that `roost check` passes
under one tyto to pass under every later one: the format grows only by optional keys, new kinds of file and new words in
closed lists. That is an aim, not a guarantee. A change it cannot absorb takes a new format version and a migration
path. The rule, and what it does not cover, is in [compatibility](reference/roost.md#compatibility).

**Decoding is strict.** Every hand-written file goes through one bounded, strict YAML reader: no anchors, aliases,
merge keys or custom tags, no unknown or duplicate keys. A misspelt key is refused, not ignored, so a mistake shows at
`roost check` and not as a quiet default in a run. An older tyto refuses a roost that uses something newer, whole,
rather than reading part of it. Files tyto writes for itself are JSON, read as strictly.

**Absence is the only way to ask for a default.** A written zero or empty value where leaving the key out means the
default is refused, so a file never holds two spellings of one meaning.

**Errors about a file name the file and a fixed reason.** They never quote a key or value, since both are file content
and file content can be real data.

**Machine files and scenarios are plain data.** They hold no template language and no expressions. Every check over
them is a fixed function with fixed bounds; expansion and evaluation are where unbounded work and bound holes hide.
Repetition is the job of tooling that writes the files, not of tyto reading them.

**A machine file is an independent oracle.** It states, as plain data, the resources and answer forms a machine
should give. Fixture builders, tests and `roost check` read it, so a fixture stays independent of the simulator it
checks.

**One admission for serve and check.** `tyto serve` and `roost check` run the same start, so a roost that checks is a
roost that serves, and every refusal a node could make at start is found before a test run. See
[how a start is admitted](reference/roost.md#how-a-start-is-admitted).

## The threat model and bounds

**A BMC malfunctions; it is not an adversary.** A broken BMC sends huge or endless bodies, malformed JSON, links that
loop or nothing at all. tyto defends against that fully. Input crafted to defeat the sanitizer is out of scope: defending
against it costs far more than the realistic risk, and the roost and the operator are trusted anyway. The hard line is
that no real secret leaks from realistic BMC output. See [the threat model](security.md#threat-model).

**Every input is bounded, by count and by bytes.** A count cap alone is not enough: a chain of large items under the
count can still exhaust memory. Each bound, its value and what happens past it are in [bounds](bounds.md).

**One parse path per format.** Every format tyto reads has one definition, one bounded reader and one writer. A second
reader, however small, is an unbounded path waiting to be used.

**Errors use fixed words.** An error that quotes what a BMC sent carries a real value into logs and bug reports. Errors
are matched with `errors.Is` and say what went wrong, never with what.

**Logout runs on every exit path.** A session left open on a BMC uses one of its few slots and is a leak of its own, so
logout is deferred and runs on errors, signals and panics.

**A run removes only what it made.** Cleanup that removes parents it saw missing can remove what another run, or the
operator, put there.

**The tool under test is not an attacker either.** A served node's clients are not treated as hostile; what is
guarded is the operator API, below.

## Raw data stays on the machine

**Capture sanitizes by default.** Only `--raw` on the command line skips it. An environment variable or a settings file
is easy to leave set and forget; a flag is typed each time.

**Raw output is marked, and the marker comes off last.** An `UNSANITIZED` file marks raw output. It is removed only as
the last write of a run whose output is complete and clean, so an unmarked output never holds an open finding, and
serve refuses marked input. See [the marker](data-path.md#what-raw-means-and-the-marker).

**Raw output is written where git ignores it.** Raw files are created readable by their owner alone, only at a new
path, and inside a work tree only where git ignores them. A capture cannot be committed by accident.

**Capture redacts credentials as it writes.** Credential headers and the password field are redacted in what it
records, so the secrets it logged in with do not sit in its raw output. A raw capture is still raw: it holds every
identifier the BMC sent, and is treated as [security](security.md#assets) says.

**Pseudonyms are keyed and consistent.** Each identifier is replaced by an HMAC-drawn pseudonym, the same one in every
file and notation, so a sanitized capture still serves: links, relations and joins survive. Pseudonyms fall in
reserved documentation ranges so they are recognisable without the key. A run given no key draws its own and throws
it away, so its pseudonyms cannot be matched later; a key given for pseudonyms that agree across runs is never kept in
a work tree, since with it a guessed original can be confirmed.

**Findings are named by place, never by value.** The report and `capture verify` say which file, pointer and class a
finding has. A report that quoted the value would spread it.

**Verify needs no key.** `capture verify` scans an output on its own, so whoever holds a capture can check it before
they share it. Sanitize runs the same final scan on what it writes and is never laxer than verify.

**A roost's sanitizer rules may only tighten.** A roost rule can make a property more protected, never less: a rule
that kept original bytes would switch off the checks that catch what no rule foresaw.

**Capture is read-only toward the BMC.** It sends GET and the session create and logout it needs; a guard refuses
anything else before it is sent. Characterizing a unit must never change it.

**tyto reads its own formats.** Serve takes only capture directories, and the sanitizer only tyto's own captures and
traces, plus the two outside forms [concepts](concepts.md#three-layers) names. Every reader is one more parse path to
bound and test; foreign formats are converted outside tyto or recaptured.

## Machine, controllers and surfaces

**The machine holds the truth.** Power, resets, boot settings, firmware and keys live in one machine model, the single
source of truth. Every surface shows the same machine, and a new surface adds a view, not a second copy of the state.
See [layers](architecture.md#layers).

**Controllers hold what they accepted; surfaces own no part of the machine.** A controller holds its own identity,
readiness, sessions and the settings it accepted until the machine consumes them. A surface translates one protocol and
holds only its own life and, while stale, the copy it answers from. A write goes from the surface to its controller
only, and only a controller acts on the machine, so readiness,
lockdown and session limits always apply.

**A controller's power is the machine's.** When the machine loses AC, its controllers go dark with it, sessions
included.

**A physical act is not a request.** The operator's button, AC cycle and reseat apply with their physical effect,
which may be none (a button with AC off does nothing); a controller's request goes through the machine's guards and
can be refused. A person at the machine is not asked for permission.

**Replay and model are two starts of one node.** A replayed node serves its capture as it is, with no machine behind
it. A modelled node starts in the state its capture shows, settled in virtual time, and a capture no settled state
matches is refused. Both run the same controllers and surfaces, so what a capture answers is served the same way
whichever start it takes, and a capture can be served before anyone has written a platform tree for it.

**A restore is all or nothing.** Every part of a snapshot is checked before anything changes, so a refused restore
leaves the node as it was and a test never runs on half a state.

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

**A run says what stood in for the machine.** Whichever layer serves, the status lists each value that did not come
from a capture, with its `from` word, so a result is read with its stand-ins in view.

## Determinism

**No logic reads the wall clock.** Time comes through the `clock` package. A test drives a `clock.Driven` and advances
it only once the code under test is waiting, so tests wait on events, never on time, and do not flake. The
`testing/synctest` bubble is used only to bound timers that cannot take an injected clock.

**No `math/rand`.** Every draw is keyed: noise, session tokens and fault probabilities by an HMAC over the node's
seed and what is drawn, replica identities over the deployment id. The same seed repeats the same draws. A node given
none draws its own, and status reports it; `--seed` gives it on the command line. Giving one in a scenario is planned.

**Real clients get real time.** A virtual clock suits a scripted driver that triggers each step. A client with its own
wall-clock timeouts runs against the wall or a scaled clock (`clock-scale`), since advancing virtual time under it would
test timeouts it never set.

## Scenarios

**Scenarios are plain data.** A scenario has steps, checks on the answers, saved values and placeholders from a closed
set of whole names; nothing in it is evaluated. A file that can only be substituted can be bounded, checked by
`roost check` before it runs, and read by someone who does not know tyto's code. See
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
them.

**Scenario data stays servable.** Machine state, acts and timing stay declarative in the roost, never in Go test code,
so a scenario can be loaded into `tyto serve` as a ready-made mock: `serve --scenario` starts it and preloads its
`schedule` of acts.

## The operator API

**It is a separate listener, out of the tool's reach.** The operator API changes what the node answers, so a tool that
could reach it could change the test that judges it. It binds loopback by default, or a unix socket, takes a token
from `TYTO_ADMIN_TOKEN` only (or, where none is set and the listener is private, one drawn and told on standard output),
and the run's status reports when it is exposed. See [the operator API](guides/operator.md).

**Operator state is reported, not hidden.** Status lists the pins in force, and the request list marks each answer a
pin or a fault changed. Pins are never saved in a snapshot, so a restored state is the machine's, not the last test's
overrides.

**Its contract is generated.** The OpenAPI document is generated from the routes the server runs, and pinned by a
golden test, so it cannot drift from the code. Bodies are decoded strictly, under a size cap, and errors carry a status
and nothing else. See [the reference](reference/operator-api.json).

## Testing

**Tests come first, and fail on an assertion before the code exists.** A test that fails only to compile proves
nothing about the behaviour.

**Each behaviour has a test that fails when it breaks.** A positive test, a negative one, or both where each catches
what the other misses. A test that restates the code, or only mirrors its partner, earns no place.

**Unit tests sit beside their code; composition tests apart.** `x_test.go` tests `x.go`. A package's end-to-end and
composition tests live in a test-only `<package>/e2e`, named for the behaviour they pin, such as `node/e2e` and
`capture/e2e`. A test never keeps its own copy of a rule another package owns; it uses that package's code.

**Fixtures apply exactly the tool's rules.** A fixture builder that copies a rule drifts from it and then lies. tyto's
capture-directory and trace fixtures are what capture and record write when they run, in the test process, against a
synthetic BMC answering from a public DMTF mockup.

**The release build carries no test hooks.** Hooks compile in only under the `testhooks` tag. Tests run with the tag;
the tests of what only the release build does run without it, because the release binary is the untagged one.

**Fuzz what reads untrusted bytes.** Native fuzz targets cover the parsers, decoders and guards that read BMC output,
roosts, captures or user input, seeded from their table cases; their findings stay as seeds. Tools that read only the
repository's own files are not fuzzed.

**A flaky test is a bug.** It is fixed and proved over hundreds of runs, never rerun until green.

See [development](development.md) for how these run.

## Dependencies and interfaces

**The standard library first, then the de facto library for the job.** Cobra for the command line, the de facto YAML
library under tyto's strict reader, an OpenAPI framework for the operator API, `os.Root` for confined file access. A
dependency is less code to own. Custom code needs a stated reason, and the few there are say so in their package
comment: `internal/wire` exists because `net/http` canonicalises headers that tyto must record and replay byte for
byte; the sanitizer reads Prometheus metrics text with its own bounded reader so the release binary keeps one parse
path and a short module list.

**The release binary links a fixed list of modules.** A test holds it to `scripts/release-modules.txt`, so a test-only
dependency cannot reach the release by accident.

**tyto's interfaces are the command line, the operator API and the roost format.** Each is versioned on its own.
A change one cannot absorb takes a new version and a migration path; none is promised forever. The Go packages carry
none, so they can be reshaped for readers without a deprecation cycle.

## Unix only

tyto builds for Linux, macOS and the BSDs, and only for them. It relies on unix mechanisms throughout: `flock` on a
capture directory, owner-only file modes for raw data and keys, the kernel's path rules for where raw output may be
written, process groups to stop a client tool and everything it started, and unix-domain sockets for the operator
listener. One family of systems keeps each of those exact, with no second code path to test.
