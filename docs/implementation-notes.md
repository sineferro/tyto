# How it works, and why this way

This page follows [architecture.md](architecture.md). That page names the parts; this one names packages, and says how
the mechanisms a contributor is most likely to trip on work: what each guarantees, why it is built that way, what was
rejected, and what breaks if it is "simplified". [Design decisions](design-decisions.md) says what tyto holds to; this
page says how the code keeps it. Each section is a summary: the precise contract is in the package doc comment it links
to, and wins where the two differ.

## Time: the clock

**Guarantee.** No logic reads the wall clock. An advance, of a test's `Driven` clock or a node's `Scaled` one, steps
through every instant a timer falls due on its way. See [package clock](../clock/doc.go) and, for `Scaled`,
[package nodeclock](../internal/nodeclock/doc.go).

**Why.** Stepping makes an outcome independent of how finely time is advanced: a flash, a boot or a cut lands at its
own instant whether the operator advances an hour once or a minute sixty times. Jumping straight to the target was
rejected: it fired late timers at the wrong instant, and every feature grew its own correction for coarse steps.

**Trap.** A test that advances before the code under test has armed its timer flakes; it waits with
`Driven.BlockUntil` first. `BlockUntil(n)` counts every pending timer, whoever armed it, so when another goroutine
re-arms in reaction to a fire, one `BlockUntil` and one `Advance` over several deadlines races: advance one deadline at
a time. A client with its own wall-clock timeouts runs on the wall clock, or one the operator's `clock-scale` act
speeds up, since advancing
virtual time under it tests timeouts it never set. Guards on tyto's own resources (socket deadlines, the pause between
quick restarts, expand slots) stay on the wall clock on purpose: a node clock may stand still indefinitely.

## Waiting on events, and the testhooks tag

**Guarantee.** A test waits on an event, never on time. Where the code has no event to wait on, a hook supplies one,
compiled in only under the `testhooks` build tag: an untagged `hook.go` holds the no-op the release links, and a tagged
`hook_testhooks.go` holds the hook and the exported setter that other packages' tests call. A function or a
bound that only the package's own tests replace is declared the same way: plain in `hook.go`, a variable in
`hook_testhooks.go`. `release_test.go` fails if a hook symbol reaches the untagged binary.

**Why.** A sleep is either too short on a loaded machine or wasted on an idle one; an event is exact. A hook in the
release build would be a seam into timing and state that users run but no user needs.

**Trap.** Tests run tagged; only the tests in `!testhooks` files run again untagged, because the release is untagged.
A test that needs a hook goes in a file tagged `testhooks`; one left untagged fails to build in the untagged lint and
vet. See
[development.md](development.md#the-testhooks-tag-and-the-release-build).

## Wire bytes: internal/wire

**Guarantee.** Capture, record and the Redfish view speak HTTP/1.1 through [internal/wire](../internal/wire/doc.go),
byte for byte and bounded.

**Why.** `net/http` canonicalises header names, loses their order and adds headers of its own, so it cannot record a
BMC's bytes or serve them back. The custom code is the price of byte-exact replay.

**Trap.** Swapping in `net/http` "for simplicity" silently changes every served header. Two details are easy to lose:
the answer to a HEAD has no body whatever its `Content-Length` says, so a client that read one would hang or misframe
the next answer; and a chunked request is refused rather than half understood, since misframing it desynchronises the
connection.

## One bounded parse path per input

**Guarantee.** Each kind of input has one reader, bounded by bytes and by count: hand-written YAML through
[internal/yamlread](../internal/yamlread/doc.go); BMC bodies through the strict decoders of
[internal/redfish](../internal/redfish/doc.go) and [internal/rfbody](../internal/rfbody/doc.go), which refuse a name given twice or count it for the caller to refuse;
tyto's own JSON, such as a snapshot,
through [internal/jsonwalk](../internal/jsonwalk/jsonwalk.go) within the bounds its caller names.

**Why.** A bound is only as good as the path that skips it. The second reader is the one nobody fuzzes, and the one a
malfunctioning BMC's endless body finds.

**Trap.** "Just unmarshal it" in a new place, a snapshot or a test fixture builder included, is a second, unbounded
path. Add to the existing reader instead. The limits themselves are listed in [bounds.md](bounds.md).

## The machine holds the truth

**Guarantee.** The machine is the one state of a node; controllers hold only what is their own (identity, readiness,
sessions, accepted settings), and surfaces hold nothing of it. The machine has one writer, which applies each command
and each due transition whole and publishes an immutable view. A controller's deferred effect lands inside the
writer's step, through a hook, so no reader, a snapshot included, sees the machine without an effect whose event has
passed. See [package machine](../machine/doc.go) and [package controller](../controller/doc.go).

**Why.** Every surface then shows one machine, and a new surface adds a view, not a copy to keep in step.

**Trap.** Landing a deferred effect "when the controller is next asked" looks simpler and is wrong: a status or a
snapshot read in between sees a state that never existed. Caching machine state in a controller or a view is the same
mistake.

## Restore: prepare, then commit

**Guarantee.** A restore changes everything or nothing. The machine's snapshot is read and checked by `Prepare`, each
controller's state by its own `Prepare`, desync state against the level's rules; only when all pass does `Install` make
the machine's state one step, and the controllers commit. Pins are dropped and surface states ended, since neither is
part of a snapshot.

**Why.** A test that runs on half a restored state passes or fails for reasons nobody can reproduce.

**Trap.** A snapshot saves the machine and then the controllers, in two steps. It holds the BMC's writer turn over both,
so that no write and no countdown that a controller ends by itself lands between them. What the controller changes of
its own and of the machine together must be done in that turn, and nothing that holds the turn may wait for the
operator's lock.

**Trap.** Applying each part as it is read is shorter and leaves a refused restore half done. Anything new a snapshot
carries must be checkable before the first commit.

## Level moves: the barrier

**Guarantee.** A move to another bundle is one step to the node's clients, behind a barrier at the life's door.
Sessions and pins are lost; what carries across is listed in
[the operator guide](guides/operator.md#move-to-another-bundle). See [package node](../node/doc.go).

**Why.** A client must never read an answer of one level on a connection of the other. Counting a request done when
its handler returned, rather than when its answer was out, let a move cut an answer mid-write.

**Trap.** A client that takes one part of a long answer within each guard would hold the move for the parts times the
guard. So the door, as it closes, hurries every answer being written: what is left of it has one guard in all, and a
client that has not read it by then is cut.

**Trap.** The operator API stays open while a move drains, because a draining request may wait on node time that only
`clock/advance` moves; holding the operator lock through the drain deadlocks. It is held only while the state is taken
and handed over.

## Firmware update

**Guarantee.** An update runs in phases on the node clock, under a lock the roost states, and the platform's firmware
steps judge it at acceptance. See [package controller](../controller/doc.go) and `Allowed` in
[machine/fw](../machine/fw/fw.go).

**Why.** The Redfish standard requires no lock, so a lock in code would be one machine's behaviour forced on all. An
apply is interrupted only by what the machine's chart carries to the part, so the outcome is modelled from power and
resets, not from the kind of request. Judging only what changes keeps an untouched part that matches no bundle from
blocking every update.

**Trap.** Matching the machine's whole state against the graph refuses updates for parts they never touch. A host
power-off or standby never reaches a controller's own image, which sits on standby power: a chart that says it does is
refused when a machine is built on it, so a start and `roost check` refuse it.

## Surface life: the gate and the port hold

**Guarantee.** A surface (the Redfish service) has a life apart from its controller, and the node's Redfish socket
suits its state before the change that set it returns. See [view/life](../view/life/life.go) and
[package node](../node/doc.go).

**Why.** A refused connect and a reset connection are what the surface's states are modelled to look like to a client,
and the operator's act must have taken effect when it answers, or a test races its own setup.

**Trap.** Holding a port without listening is proved on Linux only. Elsewhere the node accepts each connection and
resets it, and logs that it does; tests of the refusal skip there. Closing the listener without holding the port would
let another process take it.

## Stale surfaces

**Guarantee.** A stale surface answers reads from a copy taken at the instant it went stale. Each read decides copy or
live as it takes its view, after any wait it makes, so a relayed controller answering within that read uses the same
copy. A write under way at that instant may be in the copy in part, its machine half without what the controller stores,
since the copy waits for no write. Writes are judged on the live machine and do not refresh the copy. Status lists what
the copy hides as `desync` rows `by: stale`. See `Request.Stale` in [package controller](../controller/controller.go).

**Why.** One instant for one read keeps an answer and the relayed parts inlined into it consistent with each other.

**Trap.** Deciding when the request arrives breaks a read that waits on node time: it would answer as the surface
stood when it came, not when it reads.

**Trap.** A view holds the machine alone. What a controller holds of its own and a read shows belongs in its memory, which
the copy keeps, and a read takes it by the view it answers on. See `Memory` in
[package controller](../controller/memory.go).

A stale IPMI surface has its table of users, channel, device, chassis, boot options, sensors, FRU devices, LAN
configuration, event log, serial over LAN and OEM commands read a copy and write the controller. What a later command reads of the
machine belongs in that copy. See `tableCopy` in [package node](../node/ipmi_stale.go).

## Desync

**Guarantee.** Desync (a controller reporting a write as done and dropping or deferring its effect) is a hook beside
the machine, per controller, holding an overlay of believed values; the machine keeps the truth. Entries are armed by
the operator or the schedule, for a count of attempts and a window of node time, or by a seeded pattern. Status lists
truth, each report and the cause. See [controller/belief](../controller/belief/belief.go).

**Why.** Held in the truth, a dropped write would be indistinguishable from one never made, and no surface could show
the real state.

**Trap.** A write the machine takes clears the overlay for every key it targets, changed or not; a level move keeps
only entries the new level's rules hold, and refuses the move if one in force cannot fit.

## Relays

**Guarantee.** A relayed controller answers through the exposing controller on the same truth, so both show one instant.
A relay is open while the host it waits on is at boot complete, or always where it waits on none; while shut, its paths
answer 503 in the relay's not-ready form on the exposing controller's head. A panic in a relayed controller is its
crash alone. See `relay` in [node/relay.go](../node/relay.go).

**Why.** A relay is a path through another controller, not a second listener, and its gate is the host's readiness, not
its own.

**Trap.** A relayed write skips the owner's writer turn and down check; where a turn is ever added, the exposing
controller's comes first, never the reverse, so that two writes never wait on each other.

## The schedule and operator acts

**Guarantee.** A scheduled entry makes its act through the node's own operator API, so it is validated, serialised and
answered as the same call from outside. Entries fire in due order, equal ones in the order added, one at a time and
outside every node lock. A scenario's `schedule` and `serve --scenario` load entries through the same path
(`schedule-add`). See [node/schedule.go](../node/schedule.go).

**Why.** One vocabulary of acts means a fault armed by hand, by a schedule or by a scenario behaves the same, and a
higher-fidelity layer later only has to answer the acts.

**Trap.** Calling the node's internals from the schedule "to save a round trip" skips validation and locking, and
gives schedule-only behaviour no test of the API covers.

## The trace writer's holds

**Guarantee.** A recording run's trace stays within the limits every tool that reads a trace whole takes. A line's
bytes of the trace are held once its place in the queue is taken, sized for the bodies it will name, so the bodies of
answers after it cannot spend them. Past the limit the lines after are lost, counted in a gap record at the trace's
end, and their bodies removed. See [package record](../record/doc.go) and `Hold` in
[internal/format/trace](../internal/format/trace/writer.go).

**Why.** A body is stored as it streams, but its line waits for the writer. When bytes went to whatever reached the
writer first, the bodies of later answers spent the room earlier lines needed, and under load a run kept none of its
lines. The writer also keeps room past the limit for the gap and stop records, so a full trace still says what it lost.

**Trap.** Taking a line's bytes when the writer reaches it, rather than when its place is taken, brings the starvation
back. So does sizing a place without the upload parts its line will name: the line comes out larger than its hold, and
a second hold races the bodies after it.

## Raw-data flow

**Guarantee.** Raw output is marked by an `UNSANITIZED` file, its first file, written before any real value. The
marker comes off only after a clean scan, and a run that fails after that puts it back. A marker rewritten in place is
renamed over the old one, never removed and written again. Pseudonyms are drawn from a keyed HMAC, the same in every
file of a run. See [data-path.md](data-path.md#what-raw-means-and-the-marker), [security.md](security.md) and
[internal/marker](../internal/marker/doc.go).

**Why.** Serve refuses marked input, so the marker is what keeps raw data from being served by mistake; the only
unmarked output is one a scan has passed.

**Trap.** Removing and recreating a marker leaves an instant with none, which a crash makes permanent; removing it
before the output is complete unmarks what was never scanned.

## Gates

**Guarantee.** A gate case has one carrier: a Go subtest named by its id, or the scenarios a case line names, never
both. `make gate` judges each gates file against one test run and one scenario run. `go test ./internal/dev/gatecheck`
pins that the repository's files name real packages and real scenarios, and that every scenario of the test roost
belongs to a case. See [development.md](development.md#test-layers) and
[internal/dev/gatecheck](../internal/dev/gatecheck/main.go).

**Why.** The same case lines run on a site's roost, so a site proves its machines with the gates tyto proves itself
with. Two carriers would let one pass while the other fails.

**Trap.** A case missing from a run is a failure, not a pass; a pending case is reported, never silently skipped.

## Test layout

**Guarantee.** `x_test.go` and `x_<aspect>_test.go` test `x.go`. Composition and end-to-end tests live in a test-only `<package>/e2e`, named
for the behaviour they pin (`node/e2e`, `controller/e2e`, `capture/e2e` and others). Helpers both sides need live once
in a node-free `<package>test` package, such as [node/nodetest](../node/nodetest/doc.go).

**Why.** A reader looking for what pins `x.go` finds it beside it, and a composition test sees only the exported API, as
a user does.

**Trap.** A test of node's unexported internals stays in `node`; one that needs a test-only export reaches it under
`testhooks` only, and so runs only tagged. Prefer reading state through the operator API, which runs in both builds.
