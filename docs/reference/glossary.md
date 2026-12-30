# Glossary

The terms of a simulated node, its operator and its tests, in alphabetical order. The terms of a roost, a capture and the
sanitizer, such as family, bundle, controller set and the `from` words (`capture`, `manual`, `emulated`, `provisional`), are
in [roost's glossary][roost: glossary.md].

**Act.** A write of the operator API, any but the restore and its check, named by its operation id (`machine-button`,
`clock-advance`): what a scenario's operator step makes of the node rather than send it a Redfish request, such as
pressing the power button, staging firmware, adding a protocol fault, pinning a value or advancing the clock.

**Case id.** The id of a gate case, `T-<SUITE>-<number>`. It names a subtest, or a case line that names the scenarios
carrying it, in a gates file under `testing/gates/`. A new case takes the next free number in its suite.

**Gap.** Something a sanitized capture shows that the roost does not yet say, such as an answer form the family does not
state or a measure no stated row binds. `tyto roost gaps`, which is `roost gaps` with a node to try a proposal on, lists
them by class and place, never by value.

**Gate.** A run of the cases a gates file lists, Go tests and scenarios alike, judged by exit code:
`make gate GATES=<file>`, or `make gate ROOST=<dir> GATES=<file>` for the case lines on another roost.

**Guest.** The operating system, with its firmware, that runs in the virtual machine of a host served with `--vm`.

**Host fault.** A fault of a host's boot the operator arms with `machine-host-fault`: a POST that hangs, staged settings
left unread, a boot override ignored once, or no device to boot.

**Load ladder.** The steps a controller whose set has `load` climbs as its load rises: slower answers, refusals,
connections taken and left silent, then a last state that recovers by itself or stays stuck until a reset.

**Machine fault.** A fault of the hardware the operator sets on a modelled node: a signal held, frozen or offset, a
part removed or seated badly, a link set narrower or down, or a part's condition (`warning` or `critical`, not to be
confused with a capture's condition). The hardware model's `faults` says what a reseat under power leaves and which
events end a condition.

**Node.** The simulated managed node `tyto serve` starts: a Redfish endpoint answering as the machine's controllers do,
and an operator listener beside it.

**Operator API.** The listener beside a node that a test or an operator drives: status, pins, faults and the
machine's physical acts. The options and what `serve` prints call it `admin`.

**Pin.** A value the operator fixes on a node, which the node then serves whatever the machine does.

**Placement.** Where a machine stands, as its slot in a rack, which a tool reads from places of its bodies that the platform
tree names. `tyto serve --place` gives it.

**Proposal.** The YAML `tyto roost gaps --propose` prints to close a gap, with the file and pointer it belongs at. It is
printed, never written.

**Run validity.** The part of a node's status that says how much of what it served was characterized and how much was
a stand-in, each row naming its controller.

**Stale.** A state of a surface, which answers every read from a copy of its controller's state taken as it went stale.
A write through it is taken by the machine, and a read shows the old value until the surface catches up.

**Stall.** An update the operator holds in one of its phases with `update-stall`, until a clear lets it go on.

**Surface.** One protocol's view of a controller, Redfish the first and IPMI over LAN the second. It shows its
controller's belief and carries the requests that change the machine through that controller.

**Surface life.** The states a surface can be in, up, stuck, crashed, restarting or stale, and what moves it between
them: the operator's `surface-set`, the triggers of a controller set's `surface-life`, and its load ladder.

**Symptom.** What the operator arms on an attested part with `attestation-arm`: measurements unlike the reference
(`mismatch`), no certificate (`missing-certificate`), or the recovery image (`recovery`).

**Test CA.** The certificate authority `serve --test-ca` re-signs attested parts under, its root drawn from the
deployment's id alone. Anyone who knows the id can draw its keys, so it is for tests only.

**Test roost.** tyto's own roost, `testing/roost/`, whose families, trees, machines and scenarios are synthetic: a copy of the
roost project's, with more machines and scenarios. A new behaviour is proved on an artificial machine there.

[roost: glossary.md]: https://github.com/sineferro/roost/blob/main/docs/reference/glossary.md
