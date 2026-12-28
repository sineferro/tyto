# Concepts

tyto is a hardware-out-of-the-loop (HOOTL) kit for out-of-band management and the machines behind it. It gives a tool
under test a managed node to work on, without the machine: a management controller that answers from a capture, and a
machine behind it that reacts by stated rules. What tyto serves comes from that capture and those rules, and is no proof of
how the hardware behaves.

## Where to start

Five guides take a newcomer from start to finish: make a roost, write scenarios, run tests, characterize hardware and
test a tool. The README's [Start here](../README.md#start-here) lists them. What follows says what the pieces are;
[design decisions](design-decisions.md) says why they are so.

## In use

`tyto serve` starts a simulated node: an HTTPS Redfish endpoint, [IPMI over LAN](guides/ipmi.md) where its platform has it,
and an operator listener on a separate address. The tool under test points at the first two in place of a BMC. A
test or an operator drives the last, to read the run's status, pin a value, inject a fault or press a power button.
[serve.md](guides/serve.md) starts a node, [operator.md](guides/operator.md) drives it and
[test-a-tool.md](guides/test-a-tool.md) puts both to use in a test. What
the node answers comes from data: a real unit's sanitized capture, or a capture modelled on a platform tree, whose
machine then moves as the tree states.

## The host

A modelled node's BMC powers a computer, and the computer has a **host**: its POST, its OS and its console. A **backend**
runs the host. The default one is the machine's own timers, which give a computer's boot the platform's figures and no OS to
answer. `tyto serve --vm` swaps in a virtual machine, a process of QEMU that boots a guest. The seam is one-way: the machine
orders a start, a kill, a reset or a press, and the backend tells the machine what its guest did of its own accord, what
it wrote to the console and when its firmware handed over to a boot entry. The machine stays the truth about the computer's
power, POST and boot progress, and the surfaces show it. The VM owns the guest's process, its firmware variables and its disks,
and nothing the machine holds. [host-vm.md](guides/host-vm.md) says how to run one. `tyto serve --host-program` runs a program
of yours as the host's software: the machine keeps the POST, as with the timers, and the program begins once the boot is
complete. [host-program.md](guides/host-program.md) says what it is told and what its end means.

## An emulated controller

`tyto serve --emulate bmc` runs the BMC from its own firmware image under QEMU in place of the simulated controller,
behind the same operator API, roost and scenarios. The machine stays tyto's: power, the parts' firmware, the clock and the
faults are its facts, and the firmware sees them through the lines and buses a board gives it: power and reset lines,
the KCS channel, eSPI, the serial port, I2C, flash, eMMC and USB. How the image boots and is wired is an emulation file in the
roost's platform tree. [emulate.md](guides/emulate.md) says how to run one.

## Surfaces

The Redfish API is the first and deepest surface, and [IPMI over LAN](guides/ipmi.md) is the second. Others can join
over the same machine model; they are not separate products. Each surface renders its controller's belief of one
machine, so the same power, boot, firmware and key state shows through each of them. A surface has its own life, and may
be stale, so it can show a copy of what its controller held earlier while the machine has moved on.

## The characterization lens

tyto models one particular machine, from data a user gathers in a loop:

1. The user **captures** a unit, and may **record** the traffic of a client. Both outputs are sanitized before they go
   anywhere. The tools for this, and for the data they lead to, are [roost](https://github.com/sineferro/roost)'s; tyto
   has them as commands too.
2. What the captures show is written down as **characterization data**: how the controller family answers, what the
   machine holds, which generic behaviours it has and with what parameters, and which client flows run against it with
   which outcomes.
3. tyto **serves** a simulated node from that data and **checks** itself against it: served answers against the
   capture, behaviour against the scenarios.

Mockup servers serve a tree of documents; generic emulators serve a well-behaved service. Neither is about one
machine's controller. A roost can state status codes, headers, ETag forms, error bodies, refusals, relayed
controllers and their not-ready answers, session limits, timing and defects, and tyto serves what it states. Each run reports how
much of what it served was characterized and how much was a stand-in (the run-validity block of the operator API's
status). That report, not the feature list, is the difference.

## Three layers

- **Redfish facts**: standard paths, schema and registry text, privileges, `ResetType` values, query semantics. They
  live in tyto's code and in the **baseline** that roost embeds, the standard behaviour a family starts from.
- **Machine facts**: resource ids, relay prefixes, member names, header and ETag forms, key formats, firmware levels,
  capability parameters. They live in configuration with generic defaults: a family, a platform tree, a machine file.
- **Vendor and site facts**: a named product, a named controller family and its levels, a named client's flow, real
  captures, expected results on real units. They live in a roost, never in tyto.

Consequences:

- **Quirks are data.** A difference between two machines is a difference between two data files, not a branch in code.
- **Nothing tied to a vendor stays in tyto**: not in code, tests or data. tyto's own tests ask the machine under test
  for its values and never write a vendor's literals.
- **tyto serves one format.** Serve reads only capture directories, as roost's capture command writes them.

## Roosts

A roost is a kind of repository, not one repository. It holds one site's characterization data beside its captures:
families, sanitizer rule files, platform trees, machines, scenarios, tools and sanitized captures. There can be any number.
tyto keeps an artificial **test roost** in its own tree (`testing/roost/`); a site keeps its own, usually private, for its
real units.

What a roost holds, how to make one and how to fill it from a real machine are told by the project that has its format and
its tools: [roost's concepts][roost: concepts.md#roosts] and [the roost reference][roost: roost.md]. tyto reads a roost
with that project's packages. Its commands are in tyto too, as `tyto capture`, `tyto record`, `tyto roost init` and
`tyto roost pci`.

`tyto roost check` checks a roost whole: the data, as `roost check` does, and then each start and each operator step, which
only a simulator can. [The roost check](reference/roost-check.md) lists what it refuses. `tyto roost scaffold` and `gaps` are
roost's too: they [start a platform tree from a capture][roost: author.md] and list what a roost does not yet say. tyto's `gaps
--propose` also starts a node on each capture it puts into a tree. `tyto roost compare` is tyto's own: it [holds what is served
to what was captured](guides/compare.md).

## Capabilities

A capability is behaviour that a controller's data cannot say: a reset that reboots a controller, a boot override that
expires, a staged settings write, a virtual-media mount. Rules:

- A capability is named for what it does, never for who does it.
- It is switched on by name in a platform tree and takes parameters. One not named is off.
- Two families that differ in a behaviour differ in a parameter. When no parameter can express the difference, the
  capability is widened or a new one added. A vendor branch is never added.
- Each capability is proved on an artificial machine in the test roost.
- Its name and its parameters are part of the roost format, and its behaviour is tyto's.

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

[roost: author.md]: https://github.com/sineferro/roost/blob/main/docs/guides/author.md
[roost: concepts.md#roosts]: https://github.com/sineferro/roost/blob/main/docs/concepts.md#roosts
[roost: roost.md]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md
