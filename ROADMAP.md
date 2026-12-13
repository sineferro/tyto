# Roadmap

A minor version marks a milestone reached; patch versions carry the steps toward the next milestone and fixes in
between. Each interface is versioned on its own: the roost format as `tyto/v1`, whose rule is in
[the roost reference](docs/reference/roost.md), and the operator API under `/admin/v1`. tyto aims to keep each version
compatible; where it cannot, the interface moves to a new version with a migration path. No version is promised forever.
The Go packages carry no compatibility promise at any version: tyto's interfaces are the CLI, the operator API and the
roost format.

## v0.1: the first public release

- Capture a Redfish BMC read-only, sanitized by default, and verify that a sanitized capture holds nothing it should
  not.
- Record a client's traffic to a BMC through a loopback relay, and sanitize the trace.
- Serve a node from a capture: a replay, or a modelled node whose power, boot, settings and firmware state change as
  its roost models them, with a run-validity report of every value that is not from the capture.
- Firmware update through the Redfish API: a served node takes an image pushed or fetched, judges it by digest, refuses as the
  roost says its BMC does, runs the update through its phases on the node's clock, and moves to the level whose
  versions it then holds. A roost's step graph says which level moves a site allows.
- Roosts: the repositories of families, platforms, machines, scenarios and captures that hold everything that makes
  one machine differ from another. The roost format is versioned from v0.1 on: later releases aim only to add to it,
and a change they cannot absorb comes as a new format version with a migration path.
- Scenarios: scripted client runs and operator acts against a served node, checked when a roost is checked.
- The operator API, with an OpenAPI document.

## Toward v0.2: the roost kit and the first breadth (v0.1.x)

- The characterization loop as one documented, tested flow: capture, write the family, platform and machine, check,
  serve, and prove it with the machine and scenario lanes. Aids that generate repetitive machine data from a capture,
  and run reports that name the roost revision.
- Telemetry and more faults: sensors and counters that move, and faults beyond the protocol faults, desyncs and update
  refusals that exist, with the scenarios that drive them.

## v0.2: a complete management controller

Beyond the accounts, roles, sessions and lockout that exist: controller capacity under load, events and logs, and
attestation replay. Each behaviour is a capability a roost switches on.

## v0.3: IPMI

The IPMI surface over the same machine model, including Serial over LAN.

## v0.4: a host behind the controller

A virtual host under the simulated controller: boot, identity, network boot and the host-side interfaces a controller
talks to.

## Later

Emulated controller firmware, more kinds of device, and more surfaces, each over the same machine model.

In-band characterization data, such as `lshw`'s JSON output, for the PCIe tree and NUMA topology a given BIOS, BMC and
kernel report.
