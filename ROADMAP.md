# Roadmap

A minor version marks a milestone reached; patch versions carry the steps toward the next milestone and fixes in
between. Each interface is versioned on its own: the roost format as `tyto/v1`, whose rule is in
[the roost reference](docs/reference/roost.md), and the operator API under `/admin/v1`. tyto aims to keep each version
compatible; where it cannot, the interface moves to a new version with a migration path. No version is promised forever.
The Go packages carry no compatibility promise at any version: tyto's interfaces are the CLI, the operator API and the
roost format.

## v0.5: emulated controllers

Real controller firmware, public firmware first, run under emulation in the place of a simulated controller, then the
whole machine emulated. An emulated controller is one more client of the machine model, joined to it by wires instead
of calls: power lines, the KCS channel, the serial port, I2C, flash and USB. Whether a controller is emulated is a
choice of the serving, as the host's virtual machine is; how its board runs is data in the roost. A refactor of the
controller, the node and the machine around that boundary follows in v0.5.1.

## v0.6: the split

The roost and what makes one, capture, sanitize and record, with the platform definitions, move to a repository of their
own, which tyto imports and which imports nothing of tyto's. The roost format keeps `tyto/v1`, and tyto keeps its
commands through v0.6 and says where each went.

## v0.7: the host's PCIe layout

In-band characterization data, such as `lshw`'s JSON output, sanitized and taken into the roost, then the PCIe tree and
NUMA topology a given BIOS, BMC and kernel report, given to the host's virtual machine and compared with the captures.
