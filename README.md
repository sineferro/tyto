# Test Your Tooling Offline (tyto)

A hardware-out-of-the-loop (HOOTL) kit for out-of-band management controllers and the machines behind them, and for
characterizing them.

tyto serves simulated nodes that a tool can be tested against without the machines. The Redfish API is its first and
deepest surface. What makes one machine differ from another is data, kept in a roost (a repository of families,
platforms, machines, scenarios and captures), never code in tyto. A node answers IPMI over LAN too, where its platform
has it. You record a machine with tyto, sanitize what it
recorded so it can be shared, and serve the result.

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

1. **Make a roost** of families, platform trees, machines and bundles:
   [your first roost](docs/guides/first-roost.md).
2. **Write test scenarios**: [write a scenario](docs/guides/scenarios.md).
3. **Run tests**, a roost's scenarios and gates and tyto's own: [run tests](docs/guides/run-scenarios.md).
4. **Characterize hardware**, by capturing, sanitizing and verifying a BMC into a roost:
   [the loop, start to finish](docs/guides/characterize.md) walks every step once on a simulated unit;
   [capture a BMC](docs/guides/capture.md) and [start a platform tree from a capture](docs/guides/author.md) take each
   in depth. Read the [security page](docs/security.md) before you capture a real one.
5. **Test a tool against `tyto serve`**: [test a tool](docs/guides/test-a-tool.md), which uses
   [serve a node](docs/guides/serve.md) and [the operator API](docs/guides/operator.md). For a tool that talks IPMI, read
   [use IPMI over LAN](docs/guides/ipmi.md). For one that needs a computer that boots, read
   [run the host in a virtual machine](docs/guides/host-vm.md). To have the BMC run its own firmware image, read
   [run a BMC from its firmware image](docs/guides/emulate.md).

Testing a specific tool: [record a client](docs/guides/record.md) to see what it asks for.

## Where it is going

[ROADMAP.md](ROADMAP.md): emulated controller firmware is next.

## Read

- Concepts: [what tyto is and how it is built](docs/concepts.md), [how data moves](docs/data-path.md),
  [security](docs/security.md), [design decisions](docs/design-decisions.md),
  [how it works, and why this way](docs/implementation-notes.md).
- References: [commands](docs/reference/cli.md), [settings](docs/reference/config.md),
  [exit codes](docs/reference/exit-codes.md).
- Contributing: [CONTRIBUTING.md](CONTRIBUTING.md), [how tyto is tested and built](docs/development.md).

## Build and test

```
go build        # the tyto binary, ./tyto (or make build)
go install github.com/sineferro/tyto@latest   # installed on the Go bin path
make check      # everything CI runs: lint (formatting included), spdx, test, race, scenarios
make test       # all tests
make help       # all targets
```

tyto builds for Linux, macOS, FreeBSD, NetBSD and OpenBSD (`make cross`). Each release ships a binary for Linux and
macOS on amd64 and arm64, and for FreeBSD, NetBSD and OpenBSD on amd64.

`make check` also runs `make scenarios`, every scenario of the test roost. One drives a public Python client, so it needs
`python3`, and the network once, to install that client.

## License

Licensed under BSD-3-Clause (`LICENSE`). Vendored DMTF mockups under `testing/testdata/dmtf/` keep their own BSD-3-Clause
license (`testing/testdata/dmtf/LICENSE.md`). So does the DMTF data built into the binary, each file under the
`LICENSE-DMTF.md` beside it: `platform/registry/Base.1.20.4.json` and `controller/files/dmtf-readonly.txt`, and
`internal/rules/files/dmtf-vocabulary.txt`, `internal/rules/files/dmtf-properties.txt` and
`internal/rules/files/public-documents.txt`.

Redfish is a trademark of DMTF. tyto is not affiliated with or endorsed by DMTF.
