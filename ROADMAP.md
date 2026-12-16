# Roadmap

A minor version marks a milestone reached; patch versions carry the steps toward the next milestone and fixes in
between. Each interface is versioned on its own: the roost format as `tyto/v1`, whose rule is in
[the roost reference](docs/reference/roost.md), and the operator API under `/admin/v1`. tyto aims to keep each version
compatible; where it cannot, the interface moves to a new version with a migration path. No version is promised forever.
The Go packages carry no compatibility promise at any version: tyto's interfaces are the CLI, the operator API and the
roost format.

## v0.3: IPMI

The IPMI surface over the same machine model, including Serial over LAN.

## v0.4: a host behind the controller

A virtual host under the simulated controller: boot, identity, network boot and the host-side interfaces a controller
talks to.

## Later

Emulated controller firmware, more kinds of device, and more surfaces, each over the same machine model.

In-band characterization data, such as `lshw`'s JSON output, for the PCIe tree and NUMA topology a given BIOS, BMC and
kernel report.
