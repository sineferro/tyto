# Test Your Tooling Offline (tyto)

<img src="docs/tyto.svg" alt="" width="150" align="right">

[![ci][ci badge]][ci] [![integration][integration badge]][integration]
[![Belfry Nightly][nightly badge]][nightly] [![release][release badge]][releases]

[ci badge]: https://github.com/sineferro/tyto/actions/workflows/ci.yml/badge.svg?branch=main
[ci]: https://github.com/sineferro/tyto/actions/workflows/ci.yml?query=branch%3Amain
[integration badge]: https://github.com/sineferro/tyto/actions/workflows/integration.yml/badge.svg?branch=main
[integration]: https://github.com/sineferro/tyto/actions/workflows/integration.yml?query=branch%3Amain
[nightly badge]: https://github.com/sineferro/belfry/actions/workflows/nightly.yml/badge.svg?branch=main
[nightly]: https://github.com/sineferro/belfry/actions/workflows/nightly.yml?query=branch%3Amain
[release badge]: https://img.shields.io/github/v/release/sineferro/tyto
[releases]: https://github.com/sineferro/tyto/releases

A hardware-out-of-the-loop (HOOTL) kit for out-of-band management controllers and the machines behind them, and for
characterizing them.

tyto serves simulated nodes that a tool can be tested against without the machines. The Redfish API is its first and
deepest surface. What makes one machine differ from another is data, kept in a roost (a repository of families,
platforms, machines, scenarios and captures), never code in tyto. A node answers IPMI over LAN too, where its platform
has it.

The data comes from a sibling project, [roost](https://github.com/sineferro/roost): its tools capture a real BMC,
sanitize what they captured so it can be shared, and make and check roosts. tyto has the capture and record commands
built in.

## Why

Hardware is scarce. Developing tools against real machines competes with everything else that needs them, and the
wait for a machine becomes the bottleneck. tyto aims to remove that bottleneck: you capture a machine to characterize
it, and tyto serves what the roost models of it: the controller simulated, and the computer's host, where a test needs
one that boots, run as a virtual machine.

Existing tools either do only part of this or simulate an ideal machine rather than a real one. Flaky management
controllers, stuck services, or power pulled in the middle of a flash are hard to reproduce on demand. tyto aims to
make them something a test can ask for.

## Start here

Read [what tyto is and how it is built](docs/concepts.md) first; [design decisions](docs/design-decisions.md) says
why it is built that way. Then pick what you want to do:

1. **Make a roost** of families, platform trees, machines and bundles: [your first roost][roost: first-roost.md], in
   roost's guides.
2. **Write test scenarios**: [write a scenario](docs/guides/scenarios.md).
3. **Run tests**, a roost's scenarios and gates and tyto's own: [run tests](docs/guides/run-scenarios.md).
4. **Characterize hardware**, by capturing, sanitizing and verifying a BMC into a roost: [the loop, start to
   finish](docs/guides/characterize.md) walks every step once on a simulated unit. [Capture a BMC][roost: capture.md],
   and [start a platform tree from a capture][roost: author.md], in roost's guides, take each in depth. Read
   [roost's security page][roost: security.md] before you capture a real one.
5. **Test a tool against `tyto serve`**: [test a tool](docs/guides/test-a-tool.md), which uses
   [serve a node](docs/guides/serve.md) and [the operator API](docs/guides/operator.md). For a tool that talks IPMI, read
   [use IPMI over LAN](docs/guides/ipmi.md). For one that needs a computer that boots, read
   [run the host in a virtual machine](docs/guides/host-vm.md). To have the BMC run its own firmware image, read
   [run a BMC from its firmware image](docs/guides/emulate.md). In a workflow of GitHub,
   [the action](docs/guides/github-action.md) starts a node for the steps after it.

Testing a specific tool: [record a client][roost: record.md] to see what it asks for.

## Read

- Concepts: [what tyto is and how it is built](docs/concepts.md), [how data moves](docs/data-path.md),
  [security](docs/security.md), [design decisions](docs/design-decisions.md),
  [how it works, and why this way](docs/implementation-notes.md).
- References: [commands](docs/reference/cli.md), [settings](docs/reference/config.md), [exit
  codes](docs/reference/exit-codes.md), [the roost check](docs/reference/roost-check.md),
  [glossary](docs/reference/glossary.md).
- The data, in roost: [the roost format][roost: roost.md] and its [capabilities][roost: capabilities.md].
  A tyto reads roosts as the roost release that it is built with does, which `tyto version` names: a roost that says something
  newer passes a newer `roost check`, and `tyto roost check` refuses it.
  A roost made for v0.5.1 or earlier works as it is: [what changed in its files][roost: old-roost.md].
- Contributing: [CONTRIBUTING.md](CONTRIBUTING.md), [how tyto is tested and built](docs/development.md).

## Build and test

```
go build        # the tyto binary, ./tyto (or make build)
go install github.com/sineferro/tyto@latest   # installed on the Go bin path
make check      # before a merge: all that CI runs but what needs a container, a virtual machine or firmware
make test       # all tests
make help       # all targets
```

tyto builds for Linux, macOS, FreeBSD, NetBSD and OpenBSD (`make cross`). Each release ships a binary for Linux and
macOS on amd64 and arm64, and for FreeBSD, NetBSD and OpenBSD on amd64.

`make check` also runs `make scenarios`, every scenario of the test roost. One drives a public Python client, so it needs
`python3`, and the network once, to install that client. It names at its end what CI runs besides, which boots guests and
firmware in QEMU: see [make targets and CI](docs/development.md#make-targets-and-ci).

## Container image

`ghcr.io/sineferro/tyto:<release>`, such as `v0.11.0`, for amd64 and arm64, runs a release's own binary beside the
[QEMU](https://github.com/sineferro/qemu-build) that a host in a virtual machine and a BMC run from its firmware need, in
`/opt/qemu`. To serve a node of a roost, with the accounts and the token of [serve a node](docs/guides/serve.md):

```
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:$PWD" -w "$PWD" -e TYTO_ADMIN_TOKEN \
  -p 127.0.0.1:8443:8443 -p 127.0.0.1:9443:9443 ghcr.io/sineferro/tyto:<release> \
  serve --roost my-roost --platform my-platform --accounts accounts --admin-addr :9443
```

The operator API listens inside the container alone unless `--admin-addr` says otherwise; publish it where the tool under test
cannot reach it. Publish IPMI with `-p 8623:8623/udp`. For KVM add `--device /dev/kvm`, and a group that may open it. Under a
rootless engine leave `--user` out, as root there is you. To try it, `ghcr.io/sineferro/tyto:latest` is the latest release;
anything that must not change under you names a release, or better its digest. The image has no git, which the capture commands
need to write into a git work tree: roost's own image has it. `make container` builds one from a checkout, as `tyto:local`.

## License

Licensed under BSD-3-Clause (`LICENSE`). The DMTF data built into the binary keeps its own
BSD-3-Clause license: that of [libhootl](https://github.com/sineferro/libhootl#licence), and the file that
[roost's README](https://github.com/sineferro/roost#license) names. The binary also has packages of
[updraft](https://github.com/sineferro/updraft) in it, which are under Apache-2.0. The `LICENSES.txt` of a release has the
licenses of every module in it, and updraft's `NOTICE`: whoever gives the binary to others gives them with it.

The container image also holds QEMU, which is under GPL-2.0, and the libraries built into it. Their licenses are in
`/opt/qemu`, and their source is an archive of the [qemu-build](https://github.com/sineferro/qemu-build) release that the image is
built on.

Redfish is a trademark of DMTF. tyto is not affiliated with or endorsed by DMTF.

[roost: author.md]: https://github.com/sineferro/roost/blob/main/docs/guides/author.md
[roost: capabilities.md]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md
[roost: capture.md]: https://github.com/sineferro/roost/blob/main/docs/guides/capture.md
[roost: first-roost.md]: https://github.com/sineferro/roost/blob/main/docs/guides/first-roost.md
[roost: record.md]: https://github.com/sineferro/roost/blob/main/docs/guides/record.md
[roost: roost.md]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md
[roost: security.md]: https://github.com/sineferro/roost/blob/main/docs/security.md
[roost: old-roost.md]: https://github.com/sineferro/roost/blob/main/docs/guides/old-roost.md
