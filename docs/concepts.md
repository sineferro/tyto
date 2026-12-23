# Concepts

tyto is a hardware-out-of-the-loop (HOOTL) kit for out-of-band management and the machines behind it. It gives a tool
under test what a real managed node gives it, without the machine: a management controller that answers as that
machine's controller answers, and a machine behind it that reacts as the real one does.

## Where to start

Five guides take a newcomer from start to finish: make a roost, write scenarios, run tests, characterise hardware and
test a tool. The README's [Start here](../README.md#start-here) lists them. What follows says what the pieces are;
[design decisions](design-decisions.md) says why they are so.

## In use

`tyto serve` starts a simulated node: an HTTPS Redfish endpoint, [IPMI over LAN](guides/ipmi.md) where its platform has it,
and an operator listener on a separate address. The tool under test points at the first two, as it would at a real BMC. A
test or an operator drives the last, to read the run's status, pin a value, inject a fault or press a power button.
[serve.md](guides/serve.md) starts a node, [operator.md](guides/operator.md) drives it and
[test-a-tool.md](guides/test-a-tool.md) puts both to use in a test. What
the node answers comes from data: a real unit's sanitized capture, or a capture modelled on a platform tree, whose
machine then moves as the real one would.

## The host

A modelled node's BMC powers a computer, and the computer has a **host**: its POST, its OS and its console. A **backend**
runs the host. The default one is the machine's own timers, which give a computer's boot the platform's figures and no OS to
answer. `tyto serve --vm` swaps in a virtual machine, a process of QEMU that boots a guest. The seam is one-way: the machine
orders a start, a kill, a reset or a press, and the backend tells the machine what its guest did of its own accord, what
it wrote to the console and when its firmware handed over to a boot entry. The machine stays the truth about the computer's
power, POST and boot progress, and the surfaces show it. The VM owns the guest's process, its firmware variables and its disks,
and nothing the machine holds. [host-vm.md](guides/host-vm.md) says how to run one.

## An emulated controller

`tyto serve --emulate bmc` runs the BMC from its own firmware image under QEMU in place of the simulated controller,
behind the same operator API, roost and scenarios. The machine stays tyto's: power, the parts' firmware, the clock and the
faults are its facts, and the firmware sees them through the lines and buses a board gives it: power and reset lines,
the KCS channel, the serial port, I2C, flash, eMMC and USB. How the image boots and is wired is an emulation file in the
roost's platform tree. [emulate.md](guides/emulate.md) says how to run one.

## Surfaces

The Redfish API is the first and deepest surface, and [IPMI over LAN](guides/ipmi.md) is the second. Others can join
over the same machine model; they are not separate products. Each surface renders its controller's belief of one
machine, so the same power, boot, firmware and key state shows through each of them. A surface has its own life, and may
be stale, so it can show a copy of what its controller held earlier while the machine has moved on.

## The characterization lens

tyto aims at fidelity to one particular machine, modelled on data a user gathers in a loop:

1. The user **captures** a unit with tyto's own capture tool, and its traffic **recorded** with tyto's own recording
   proxy. Both outputs are sanitized before they go anywhere.
2. What the captures show is written down as **characterization data**: how the controller family answers, what the
   machine holds, which generic behaviours it has and with what parameters, and which client flows run against it with
   which outcomes.
3. tyto **serves** a simulated node from that data and **checks** itself against it: served answers against the
   capture, behaviour against the scenarios.

Mockup servers serve a tree of documents; generic emulators serve a well-behaved service. Neither claims to answer as
one machine's controller does. A roost can state status codes, headers, ETag forms, error bodies, refusals, relayed
controllers and their not-ready answers, session limits, timing and defects, and tyto serves what it states. Each run reports how
much of what it served was characterized and how much was a stand-in (the run-validity block of the operator API's
status). That report, not the feature list, is the difference.

## Three layers

- **Redfish facts**: standard paths, schema and registry text, privileges, `ResetType` values, query semantics. They
  live in tyto's code and its embedded **baseline**, the standard behaviour a family starts from.
- **Machine facts**: resource ids, relay prefixes, member names, header and ETag forms, key formats, firmware levels,
  capability parameters. They live in configuration with generic defaults: a family, a platform tree, a machine file.
- **Vendor and site facts**: a named product, a named controller family and its levels, a named client's flow, real
  captures, expected results on real units. They live in a roost, never in tyto.

Consequences:

- **Quirks are data.** A difference between two machines is a difference between two data files, not a branch in code.
- **Nothing tied to a vendor stays in tyto**: not in code, tests or data. tyto's own tests ask the machine under test
  for its values and never write a vendor's literals.
- **tyto reads its own formats.** Captures and traces are made by tyto's capture and record commands, and serve reads
  only capture directories. The sanitizer also takes two outside forms taken beside them: ipmitool's text dumps and an
  exporter's `/metrics` file.

## Roosts

A roost is a kind of repository, not one repository. It holds one site's characterization data beside its captures.
There can be any number. tyto keeps an artificial **test roost** in its own tree (`testing/roost/`); a site keeps its
own, usually private, for its real units. `tyto roost init` makes one and `tyto roost check` checks it. A roost's
`.gitignore` keeps raw captures and sanitized ones (`captures/raw/` and `captures/sanitized/*`) out of its history. Once
a sanitized capture has been reviewed, add it with `git add -f`, its directory and its report together.

- **Family**: how one controller family answers: its baseline, its own answer forms, key rule, relay naming, the
  not-ready answer a controller gives while it boots, **image** rows, and the sanitizer rule files its captures apply.
  An image is one firmware release of the family; each row says how that release differs. A **fingerprint** is the mark
  by which a family's controllers are told apart in a capture, such as the name of a relayed controller.
- **Sanitizer rule files**: YAML files that tell the sanitizer how to treat a property by its name. tyto embeds `base`,
  which every run applies; a roost adds its own in `sanitizer/`, and a roost's rule file may only make sanitizing
  stricter. A sanitize report lists each rule file it applied with its digest, and `tyto capture verify` holds the
  output to the roost's and the family's files it names.
- **Platform tree**: what the machine is, its hardware and power, its topology (which controllers it has and which
  answers for which), and one **controller set** per controller and firmware level, naming the capabilities it runs. A
  set names the captures it is built from, the first its primary, by reference to machines of the roost or sanitized
  captures; the tree holds no captures of its own. An optional file of **firmware steps** says which bundle may follow
  which, for the `level` act and for firmware updates. A **relayed controller** is one that answers behind another and
  is reached through it.
- **Machine**: the **oracle** a fixture is built from, as plain data: the resources and answer forms the machine should
  give. Fixture builders, tests and `roost check` read it, so a fixture stays independent of the simulator it checks.
- **Scenario**: a client flow and its expected outcomes, as plain data.
- **Captures**: a unit's sanitized capture directories in `captures/sanitized/`, each with its report beside it. The
  raw ones stay in `captures/raw/`, git-ignored.

A roost is trusted: the site that runs it writes it. Every hand-written file still goes through one bounded, strict
YAML reader, so a mistake is refused in fixed words that name the file, not misread.

## Capabilities

A capability is behaviour that a controller's data cannot say: a reset that reboots a controller, a boot override that
expires, a staged settings write, a virtual-media mount. Rules:

- A capability is named for what it does, never for who does it.
- It is switched on by name in a platform tree and takes parameters. One not named is off.
- Two families that differ in a behaviour differ in a parameter. When no parameter can express the difference, the
  capability is widened or a new one added. A vendor branch is never added.
- Each capability is proved on an artificial machine in the test roost.

Coverage grows by capability, not by product: a product is covered when its roost passes.

## Scenarios

One engine runs every client flow: provisioning, client behaviour, moving a node between firmware levels. A scenario is
plain data. It has steps, checks on the answers, values saved for later steps, and placeholders from a closed set;
nothing in it is evaluated. It names what it **needs** of a machine, such as `reset`, `virtual-media` or `relay`, and
runs on each machine of the roost that offers all of it. A machine with one relayed controller offers `relay` and one
with several offers `relays`, so a flow written for one relay never runs where there are more. A failed scenario
reports fixed words and indexes, never a value it saw. `make scenarios` runs the test roost's scenarios on its
machines, and `make scenarios ROOST=<dir>` another roost's;
[scenarios.md](guides/scenarios.md) says how to write one and
[run-scenarios.md](guides/run-scenarios.md) how to run it.

## Two kinds of proof

- **Gates** run in tyto's tree, on the test roost and synthetic fixtures. They show the engine is right: every
  capability, switch combination, bound and refusal, on artificial machines.
- **Roost runs** run in a roost, with tyto pointed at it. They check the roost's model of its machine against that
  machine's captures: served answers equal the capture, and scenarios pass.

tyto never claims real-hardware fidelity by itself. A roost that needs a capability tyto lacks fails closed.

## Run validity

A simulator that silently invents answers misleads the tool under test. So every run lists what it served on a
stand-in: the family it served on and whether tyto or the roost defined it, a firmware level it fell back to the
family's defaults for, a part of the machine's start state nothing in the capture set, anything not characterized.
Each entry names the controller it describes, the BMC for what belongs to the whole node. A result obtained on a run
with such entries means less than it appears to, and the listing says so.
