# Architecture

How tyto is put together, in concepts. This page names no packages: each package's comment says what it holds. Read
[how it works, and why this way](implementation-notes.md) next, for the mechanisms behind these layers and the packages
that hold them.

## The shape

```
            roost (data)                          tool under test
   families, rule files, platform trees,                 |
   machines, scenarios, sanitized captures               | Redfish and other surfaces
                |                                        v
                v                          +--------------------------------+
   +------------------------+              |  node                          |
   | loading and admission  |------------->|    surfaces (views)            |
   | (one bounded reader)   |              |    controllers + capabilities  |
   +------------------------+              |    machine (shared state)      |
                                           +---------------+----------------+
                                                           ^
   operator API  -- pins, faults, acts, clock, snapshots --+
   (separate listener, token)
```

## Layers

- **Formats.** Everything tyto writes and reads has one definition, one bounded reader and one writer. Those of capture
  directories, traces, sanitize reports, rule files and roost files are [roost](https://github.com/sineferro/roost)'s, which tyto
  imports; snapshots are tyto's own. Other code never parses them its own way.
- **Loading and admission.** A start either replays a capture on its family, with no platform tree, or models it on a
  tree at one bundle. Before a node starts, its inputs are resolved and checked together: the roost and its families,
  the tree and bundle, which selects each controller's set at the bundle's level, the topology and relays, and the
  capture. The capture is a directory the operator names, or else the one the exposing controller's set references: a
  roost machine's with the switches it turns on, or a sanitized capture of the roost, either with the defects it holds
  on purpose declared. A modelled capture must be the one that set is keyed by: in the family the topology gives the
  exposing controller, from the BMC image the set's key names where the family reads one, at the levels the reference
  records for the controllers behind it, and holding an answer of every exposed controller. A modelled node then starts
  in the state its capture showed, settled: the machine is stepped in virtual time until nothing is left to change, and
  a capture that no settled state matches is refused. A replayed node has no machine and serves its capture as it is.
  A refusal is of a kind, roost's or tyto's own, each with fixed words and an exit code, and names the place in the roost
  it refuses, where there is one.
- **Machine.** The state tyto models a machine as holding, regardless of how it is asked: power, resets, boot settings,
  firmware and keys, its signals and counters, and how its parts are seated, linked and faulted. It is the truth:
  surfaces and controllers read and change it through one API. Each controller holds a belief of it, which is what that
  controller reports. The belief matches the truth unless the controller's platform has a desync capability, and status
  shows where the two differ.
- **Host backend.** What runs a computer's host: the machine's own timers, or a virtual machine whose guest boots, reads
  the console and sets its clock. The machine gives a backend its orders in order and takes its words as the computer's own
  acts; the backend holds no machine state. The guest's clock is the node's and its console is the computer's.
  See [host-vm.md](guides/host-vm.md). A third is a program of the user's, `machine/software`, which has no firmware, so the
  machine walks the POST and hands over to it. See [host-program.md](guides/host-program.md).
- **Controllers.** Each answering controller of a node, with its own identity, readiness, answer forms, durable state
  and belief of the machine. The BMC and each relayed controller, which answers on behalf of another, are built the
  same way and run on the node's one clock.
- **Emulated controllers.** A controller run from its own firmware image under an emulator, in the place of a
  simulated one. It is one more client of the machine, joined to it by wires instead of calls: power lines, in-band
  channels, I2C, flash and USB. The node starts, readies, resets and loses it as it does a simulated one, and hands
  what comes for it, unread, to its own services. See [emulate.md](guides/emulate.md).
- **Capabilities.** Generic behaviours (reset, boot override, staged settings, virtual media) that a controller runs
  when its platform tree names them. They hold no vendor knowledge: parameters come from data.
- **Surfaces.** A view of the machine in one protocol. The Redfish API is the first, IPMI over LAN the second. A surface
  translates, and owns its own life (up, stuck, crashed, restarting) and the copy a stale one answers from, none of the
  machine's state.
- **Node.** One machine, its controllers, its surfaces and its operator listener, composed and served.
- **Operator API.** A separate listener, off the tool under test's network, that observes and steers a run: run
  validity, pinned values, injected faults, the clock and, on a modelled node, physical acts and snapshots. A restore is
  all-or-nothing: every part is checked before any changes, so a refused restore leaves the node as it was. Its listener
  also serves the [edge calls](guides/operator.md#a-plant-drives-the-machine), by which a plant gives a machine its air,
  coolant and power, and keeps the operator off those while it does.
- **Capture, record, sanitize.** The tools that turn a real unit into data. They are roost's; tyto's command line has
  them too.
- **Roost tooling.** Checking a roost's starts, and comparing what they serve with their captures. What writes a roost from a
  capture, scaffold and gaps, is roost's: tyto gives it the function that starts a node, so that a proposal is held to a
  start. Compare serves each set and holds what it serves to the capture it names. A check makes
  roost's check of the data, and then starts each platform tree at each bundle on its exposing set's primary capture,
  then each bundle and switches a scenario starts a machine on, as serve starts a node, so it refuses what a node's
  start would. It also holds each scenario's operator steps to the operator API; see [the roost
  check](reference/roost-check.md).
- **Scenario engine.** Runs flows as plain data against a node and reports fixed words and indexes.

## Rules that shape it

- **Data in, behaviour out.** Differences between machines are data. Code changes only to add a generic capability.
- **One admission.** A start of the roost that serve would refuse fails the roost check, because both run the same
  start.
- **Bounded everywhere.** Every boundary where bytes enter is bounded and strict, so a BMC that malfunctions cannot
  hang or exhaust a run. See [security.md](security.md).
- **Time is injected.** No logic reads the wall clock, so tests drive time and wait on events.
