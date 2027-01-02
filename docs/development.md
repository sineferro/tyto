# Development

How tyto is tested and built, for someone who wants to change it. The rules a change must meet are in
[CONTRIBUTING.md](../CONTRIBUTING.md); [CLAUDE.md](../CLAUDE.md) holds the full check list, and the
[dev-workflow skill](../.claude/skills/dev-workflow/SKILL.md) the order to work in and the traps that cost a rerun. This
page explains what the pieces are.

## Packages

The ones to meet first. Each package's own doc comment says more.

Simulator:

- `node`: runs one node, its machine, controllers, views and operator listener, through its lives and its moves between
  levels; `serve` is `tyto serve` on top of it.
- `node/blueprint`: what a node is made from: a start turned into a machine, the controllers of a life over it, and the
  rows that status says of them.
- `node/board`: an emulated controller wired to a node's machine and sockets, which knows its node by a few values and
  functions.
- `operator`, `operator/graph`: the operator API, and what answers its questions in GraphQL.
- `nodeapi`: a client of the operator API in Go. `nodeapi/bodies` has the bodies that it and the server share,
  `nodeapi/fake` is a node in memory for the tests of a program that uses the client, `nodeapi/nodetest` is what the fake and a
  real node are both held to, and `nodeapi/e2e` holds a real one to that.
- `inventory`: the file of `tyto serve --inventory`, its type, its writer and its reader. As
  `nodeapi`, it links nothing of a node.
- `controller`, `machine`: the simulated management controller, and what every machine offers its observers.
- `view/https`, `view/ipmi`: the Redfish and the IPMI over LAN listeners.
- `controller/ipmitable`: what a controller and the IPMI listener say to each other of the users, the chassis and the rest.
- `controller/update`: what a controller does with a firmware image: reading, judging and running an update of it.
- `ingest`, `emulated`: a capture read into what a node answers from, and a controller's own firmware in an emulator.
- `emulated/cpld`: the configuration port of a CPLD on an emulated controller's I2C bus.
- `compare`: the comparison of what is served with a capture.
Commands:

- `internal/command`: the `tyto` command tree. `internal/command/e2e` holds the tests of roost's authoring aids that need a
  node, run as this command runs them.
- `internal/roostcheck`: holds a roost's starts to the start a node makes of each.
- `internal/provenance`: how a roost's digest and the label of its revision are named together.

The guest's metadata address:

- `internal/cloudinit`: the service that gives a guest's cloud-init its setup. It knows nothing of what runs the guest, which
  `machine/vm` leads there.

Test support:

- `internal/dev`: the gate, scenario and generator programs, and `internal/dev/layers`, the tests of the layers beyond what
  each may import, which `.golangci.yml` says.

From [roost](https://github.com/sineferro/roost), a module of its own, tyto takes what reads and makes the data: the
layout of a roost and its platform trees, the capture, record and sanitize tools and their commands, the aids that write
a roost from a capture with the importer, admission and binding a node uses too, the capture format, the YAML reader,
Redfish bodies, the numbers of IPMI, and test support such as synthetic captures and the scripted BMC.
[Its own page][roost: development.md] lists them.

From [libhootl](https://github.com/sineferro/libhootl), another module, both take what knows nothing of either: the clock,
HTTP/1.1 byte for byte, the datagrams and sessions of IPMI over LAN with a remote console for tests, the client of QEMU's
monitor, the eSPI, I2C, KCS and SSIF ends of an emulated controller, PCI devices over vfio-user, and the limits of a question in
GraphQL. Its README lists them. A change to a package of either is made and tested there.

## Two repositories

To work on roost and tyto at once, join the checkouts in a workspace outside both, and point `GOWORK` at it:

```
mkdir <scratch>/ws && cd <scratch>/ws && go work init <roost checkout> <tyto checkout>
export GOWORK=<scratch>/ws/go.work
```

What builds the release binary (`release_test.go`, `scripts/release-mutants.sh`) and `TestGoIPMI`, whose client is a module
of its own, leave the workspace out: they judge the release of roost that `go.mod` names. With a roost that is not
released, the first fail and the last fails or is skipped. The test in
`testing/local` that compares the test roost judges that release too, and fails where it cannot be fetched.

To take a release of libhootl, publish it, do step 2 below with its name, and step 4. `action.yml` names one too, by
its commit: `git ls-remote --tags https://github.com/sineferro/libhootl` has that. To take a release of roost:

1. Publish it: a tag on roost's `main`.
2. `go get github.com/sineferro/roost@<tag> && go mod tidy`, here and in `testing/clients/goipmi`.
3. Take its test roost: `cp -R "$(go list -m -f '{{.Dir}}' github.com/sineferro/roost)/testing/roost" testing/`, then
   `chmod -R u+w testing/roost`. `go test ./testing/local` names a file that the release no longer has: remove it.
4. With `GOWORK=off` and the network: `go test .`, `go test -tags testhooks ./testing/clients`, `make lint` and
   `scripts/release-mutants.sh`. Then the whole of CI.

Never tag tyto on a roost that is not published: nobody could build it. When a release of roost mends the sanitizer, tyto
needs one too, for `tyto capture` holds the sanitizer it was built with.

tyto's test roost, `testing/roost/`, is a copy of roost's with some files of tyto's own beside it, so that a clone holds a whole
roost to serve from. `go test ./testing/local` fails where a file of the copy is not the one of the release that `go.mod`
requires. Change such a file in roost, and take it with the release. A machine or a scenario that is tyto's alone needs no
release of roost: add it here, and to the list in `testing/local/local_test.go`.

## Test layers

- **Unit tests** sit beside the code, in each package. Most take no network and no files outside `t.TempDir()`.
  What several test files of `node` share is in its `rig_*_test.go` files, by what it serves: a machine, an act, IPMI, an
  emulated controller, a host. What it shares with `node/e2e` is in `node/nodetest`.
- **Gate cases** are subtests named by a case id (`t.Run("T-CAP-042", ...)`), or scenarios that a case line names. The
  files under `testing/gates/` list them: a package line for each suite of Go cases, with the packages they run in, and
  a case line, `NAME T-X-001: scenario [scenario...]`, for each case the scenarios carry. An id has one carrier.
  `make gate GATES=testing/gates/<file>.txt` runs the tests once, and the scenarios the case lines name on the test
  roost, and fails unless every listed case ran, once, and passed. A failed case is listed with the errors its tests
  reported, and a run that failed anything else lists every test and package it failed (`gatecheck -failed`): a test
  with its errors, a package with its build's output, its first panic, or the last of its own output. A run cut short
  is no run that failed nothing: one that holds no package is refused with exit 1, and a package with no result is
  listed. CI
  judges `tools.txt`, `replay.txt`, `model.txt`, `telemetry.txt`, `ipmi.txt`, `host.txt` and
  `emulated.txt` (the Makefile's `CIGATES`) with one `make gate-ci FROM=<file>`, which takes the Go cases from the tagged
  pass `make test COUNT=1 JSONDIR=<dir>` already made (`<dir>/test-hooks.json`) instead of running the tests again, and
  still runs the scenarios; it needs `python3` and the network for the scenarios that run a client tool. `make gate ROOST=<dir> GATES=<file>` runs only the case lines,
  on that roost's scenarios of those names: a case it lacks scenarios for is pending, the Go cases are not run, and
  only a failure fails. After editing a gates file, run `go test ./internal/dev/gatecheck`, which pins what the files
  say, among them that every scenario of the test roost is named by a case line, and that every test named by a case id is
  in one of the files, or in that package's short list of those left out, with why: nothing else tells when a test that no
  file lists skips in every run. That run also holds every scenario to a
  line of `testing/gates/emulated-scenarios.list`: its name alone where `make scenarios EMULATE=bmc` runs it, and its
  name and why where it is left off.
- **The test roost**, `testing/roost/`, is a small roost of artificial machines, families and scenarios. Behaviour is
  proved on it, never on a real product: a new capability needs a machine here that switches it on. Most of its files are
  [roost's](#two-repositories).
- **The stub BMC**, roost's `testing/stubbmc`, is a scripted HTTPS server that answers from a DMTF mockup and from rules,
  and records what it was asked. Tests that need a BMC talk to it.
- **The IPMI console**, libhootl's `net/rmcp/rmcptest`, is a deterministic RMCP+ client that breaks the protocol where a test
  asks, and the client of a scenario's `ipmi` steps. It shares libhootl's `rmcp` with the server, so `testing/clients/goipmi`
  holds both to an independent library.
- **The real ipmitool** is optional here. `TestIpmitool` in `testing/clients` runs the one on the path against nodes of the
  test roost, and is skipped where there is none. `TYTO_TEST_IPMITOOL=<path>` names another, and fails the test if that does not
  run, as CI's unit job does with Ubuntu's package.
- **updraft in front of a node**: `TestStoryWithUpdraft` in `testing/clients` runs the two programs, tyto as it is here and
  updraft built from the source that `TYTO_TEST_UPDRAFT=<dir>` names, and switches an outlet with `snmpset` of net-snmp, which
  it then needs. It is skipped where the variable is unset; `scripts/check-updraft.sh DIR` runs it.
- **The pinned clients**, `redfishtool`, `bmclib` and go-ipmi, are fetched by the tests of `testing/clients` that run them,
  which are skipped where that fails. `TYTO_TEST_FETCH=1` has them fail instead, as CI's unit and race jobs do.
- **The test guest**, `testing/guest`, is a small Linux system that boots from a disk image under UEFI and answers one-line
  commands on its serial console, built from the system's kernel and EFI stub (its package comment names the variables
  that choose others, and what the build calls). `TestBoot` boots it alone in the QEMU that `TYTO_TEST_QEMU=<path>`
  names; it is skipped, as pending, where that is unset, and fails for any other cause where it is set. `make journeys` runs
  it, and fails where it is skipped.
- **The host journeys** boot that guest in a real QEMU, through a node. `make journeys` needs `TYTO_TEST_QEMU` to name
  the program, with `qemu-system-aarch64` beside it for the firmware of an Arm host, fetches the pinned kernel that
  the guest is built from with `scripts/guest-kernel.sh` into a cache (`KERNELDIR`), runs the host tests of `node/e2e`
  and that boot test, then `make scenarios HOST=vm`. The unit tests of the VM package replay recordings of what
  crossed the program's monitor and console, committed under its `testdata/`, so they run without QEMU. A journey
  compares its run with the committed recording of its name and fails if they differ; `TYTO_TEST_RECORD=<dir>` writes
  the run's recordings there, to copy over the committed ones where the change is meant. A run on another release of
  QEMU than the recording's is compared like any other, and one that differs says both releases. A recording names the
  guest by a digest of its bytes, so the guest's program is built by the toolchain `go.mod` names, which Go fetches
  where the one installed is another, or another build of the same release: a move of that toolchain makes the
  recordings again. The digest covers the kernel too, so a journey run by `go test` alone, on a guest of the system's
  own kernel, differs from its recording by the guest: export the lines that `scripts/guest-kernel.sh <cache>` prints
  first. The cases that run without QEMU are in `testing/gates/host.txt`, judged with the other gates files; the cases
  only the journeys carry are in `testing/gates/host-vm.txt`, which `make journeys` judges. The workflow `ci` runs the
  journeys ([make targets and CI](#make-targets-and-ci)). [host-vm.md](guides/host-vm.md) is the guide to the host
  itself.
- **Tests that boot a guest or a firmware are few**, and each is a whole journey on one node. What the emulator said is recorded
  and replayed in unit tests, which is where the negative cases go. A new journey replaces or extends one, or its change
  says why neither will do.
- **Fixtures built from a seed**, roost's `testing/fixtures`, turn a vendored DMTF mockup into a raw dump, a capture directory
  or a trace, with every value invented and the identity values planted where a sanitizer must find them. The seed
  fixes the output, so a failure reproduces. Nothing it builds is committed. The mockup is in
  libhootl's `redfish/redfishtest`.
- **Scenarios and machines.** `make scenarios` runs every scenario of a roost (`ROOST=<dir>`; the test roost without it)
  on every machine that has what it needs, with the same runner `make gate` uses (`internal/dev/gaterun`). It runs the
  scenario and machine pairs in parallel, one worker for each processor, and prints them in name order. It needs
  `python3` and the network the first time, for the clients it installs, and a client that cannot be fetched fails it.
  `GOMAXPROCS=1 make scenarios` runs them one at a time, to reproduce a failure that depends on the order.
  [run-scenarios.md](guides/run-scenarios.md) is the guide for a roost's user.
- **Fuzz targets** (`testing.F`) cover the parsers, decoders and guards, seeded from their table cases. Findings stay
  as seeds under `testdata/fuzz/`, and seeds run as ordinary tests. `go test -tags testhooks -run '^$' -fuzz '^FuzzX$'
  <pkg>` fuzzes one target; `make fuzz` runs them all and is slow.

## The testhooks tag and the release build

Tests run with `-tags testhooks`, which compiles in each package's hooks: seams that let a test wait on an event instead
of on time. A package with a hook has an untagged `hook.go` whose functions do nothing, which is what the release binary
links, and a tagged `hook_testhooks.go` that holds the hooks and the setters tests call. Lint and vet cover both tag sets. A test that needs a hook lives in a file tagged `testhooks`;
a test of what only the release build does, such as its fixed settings, lives in a file tagged `!testhooks`, and runs
only in the pass without the tag.

## The driven clock

No logic reads the wall clock. Time comes through the `clock` package, and a test passes `clock.NewDriven(epoch)`. A
driven clock moves only when the test calls `Advance`. Before advancing, the test waits for the code under test to arm
its timer with `BlockUntil`; advancing first is the classic flake.

## Make targets and CI

`make help` lists every target. The ones that matter day to day:

- `make test` runs every test with the tag, then the untagged pass, `make test-release`, which runs without it
  the tests the tag leaves out of the build, those in `!testhooks` files: the shard tool's `-untagged-only` finds them by
  their files' build lines and names, so a new one is picked up. A file only the release build compiles,
  such as a package's `hook.go`, is exercised by no tagged test, and these are the fewest tests that fail when one of
  those files misbehaves. `scripts/release-mutants.sh` proves it: it breaks each release file in a copy of the tree,
  one at a time, and fails unless the untagged pass fails on every one. Run it when a `!testhooks` file changes, or
  the selection does, and add a mutant for a new release file. The root package's release tests run `go build` or
  `go list` on the release build themselves, so they hold either way.
  `make race` runs under the race detector the tagged tests of the packages whose concurrency matters: those whose test
  binaries start goroutines (`-race-needs-go`: a `go` statement, or a call such as a `WaitGroup`'s `Go`, in their own tests or
  in the module's non-test code they build), less the ones `RACESKIP` in the Makefile names with the reason each is left
  out. Those that `RACESHORT` names run with `-short`, without the tests that build or install a client. An end-to-end
  package, one whose path ends in `/e2e`, builds most of the module whatever its tests are about, so `make race` fails
  until one of the two lists names it: `RACEALSO` if its tests exercise concurrency, else `RACESKIP`. `make scenarios`
  runs the test roost's scenarios. `COUNT=1` bypasses Go's test cache.
  `make test` sets `GOGC=400` unless the environment sets it, so a test that measures a process's peak memory sets that
  process's own.
- `make check` runs all that CI does but what needs a container, a virtual machine, firmware or another project, and names that at
  its end: lint, the test of the action, `make test` and the gates judged from it, `make reaper`, `make race`,
  `make cross`, the release binaries of `make dist` and their licenses, and `make scenarios`. No test result comes from the
  cache. In a work tree with changes the binaries carry the version with `-dirty`, which `make dist` alone refuses. Its
  parts may run side by side (`make check -j2`), but the test runs each fill the machine already.
- The slow packages (`SHARDED` in the Makefile) run split across several processes, balanced by the times recorded in
  `internal/dev/shard/times.txt`, at most as many processes at once as the machine has CPUs, the longest first. A
  package also runs in no more processes than that: on a machine of two CPUs, a package split four ways runs in two,
  since a third would only wait and start its own test binary again. `testing/clients` runs in a process of its own so
  that its long build of a pinned client starts early. `make times` rewrites the times from a full run here;
  `make times FROM=<file>` takes them from a run already made, such as `test-hooks.json` from the
  `timings-unit-tests` artifact of a CI run, which weighs the shards as CI's runner runs them.
  `JSONDIR=<dir>` keeps a test or race
  run's events, as `go test -json`, in that directory; CI keeps them for two weeks as each job's timings artifact, on a
  pull request too. `PART=k/N` runs one of N balanced parts of the whole.
- CI has two workflows, whose steps are make targets, but for setup and the checks with other projects. Both run on a pull
  request, at each push to it, and once for each commit that `main` gets. A push to a branch without a pull request runs
  nothing. A newer push to a pull request ends the run before it, and nothing ends a run on `main`.
- `ci.yml` is all that shows a change to be sound. Its last job, `ci`, fails unless every other job passed (`make verdict`). It is
  the one check that branch protection needs, and a release asks for it. A job is a machine, and there are as few as keep the
  run no longer than its longest test. The name of each other begins with its group: `lint` runs no program of the project,
  `unit` has the Go tests, and `functional` runs what is built:
  - `lint`: lint, the tests of two scripts, and `make cross` for each system but Linux.
  - `unit / tests`: `make test COUNT=1`, `make gate-ci FROM=` judged from it, and `make reaper`.
  - `unit / race`: `make race`.
  - `functional / e2e, release (amd64)`: `make dist` with the licenses, the container image, `make journeys`, and the action.
  - `functional / release (arm64)`: the binary, the image and the action on a machine of that kind.
  - `functional / emulation: flash`, `cpld`, `sdk` and `boards`, a machine each: the journeys of `make emulation`, by a target
    `emulation-<journey>` for each one, two at a time but for `cpld`, which is alone. An emulated board has two processors and
    the machine four. `make` names each journey that failed.
- `integration.yml` runs the released neighbours on this tyto, a job on a machine of its own for each, named by its project: on
  a pull request, and at each push to `main`. It may be red for good reason, so nothing requires it.
- On a pull request that changes documentation alone (`scripts/docs-alone.sh`: files in `docs/`, or named `*.md`), the race run,
  the journeys and the neighbours are left out within their jobs, which then pass. On `main` everything runs.
- `make dist` builds each release binary (no tags, `CGO_ENABLED=0`, `-trimpath`) and checks it with
  `go tool release check`, a tool of [libhootl](https://github.com/sineferro/libhootl/blob/main/docs/guides/release.md) (no
  build tag, so no test hook, no cgo, exactly the modules of `scripts/release-modules.txt`, and the version it will report)
  and with `scripts/check-mark.sh` (the version of roost it writes into markers). Built from `main`, a binary reports its
  commit's hash alone. `make cross CROSS_OS=<os> CROSSVET=testhooks` builds every package for a system in both tag sets and vets
  the tagged set; one architecture serves, since no file of tyto's own is constrained by architecture. Linux needs none of it:
  the tests build every package with the tag, and lint type-checks and vets every package in both tag sets.
- `make emulation JOURNEY=<journey>` boots a public firmware image in an emulated board, runs the live tests of the journey's
  packages, and judges them against its suite of `testing/gates/emulated-live.txt`; `JOURNEY=sdk-scenarios` runs the scenarios on
  the emulated BMC. `make help` names the variables it needs. `scripts/fetch-emulation.sh DIR qemu sdk` fetches the QEMU and an
  image, which it pins by URL and sha256, and prints those variables. A run of CI that fails keeps the recordings of the host's
  journeys, and the consoles of the live tests, as artifacts for two weeks.
- A release starts with a pushed tag, `vX.Y.Z`. `release.yml` then re-runs no test, but refuses unless the tagged
  commit is on `main` and `ci` passed on it there, and unless the version stamp (`scripts/version.sh`) is the tag and
  its commit. That script runs one of libhootl, in the version that `go.mod` names: the first seven characters of the
  commit, after the tag only if the commit itself has one, and with `-dirty` after it if a file was changed or added. It
  builds the binaries once, with that stamp, runs the image of them, makes an SBOM for each binary, attests them, and puts
  the seven binaries, `tyto-<os>-<arch>`, their SBOMs, the licenses of what they hold (`go tool release licenses`) and the
  checksums on a draft release, which is then published by hand. A run that failed can be run again: it replaces the draft it
  left. A tag such as `vX.Y.Z-rc.1` rehearses all of it on a draft marked as a pre-release.
  Push the tag once `main` has passed: Go's module proxy keeps a version from the first time it is asked for.
- When the release is published, `container.yml` puts its Linux binaries into an image on that of qemu-build and pushes it to
  `ghcr.io/sineferro/tyto` under the release's tag, with a build provenance attestation, which GitHub keeps. Then it puts
  `latest` on the same digest, if GitHub calls that release the latest: so not for a pre-release, nor for a repair of an older
  line, which is published with "Set as the latest release" cleared. A release's image is pushed once. Run the workflow by hand,
  on `main`, for a release that has none, or whose run failed: an image that is there is left as it is, and only what is missing
  is done. `scripts/image-names.sh` decides that, and `scripts/test-image-names.sh` tests it.
- Nothing else pushes an image, and the registry holds the releases' tags and `latest` alone, with an entry without a tag for
  each of a release's two architectures. `ci` builds the same image from every change's binary, for both, and runs it by
  `scripts/check-container.sh`, a host in a virtual machine included. A release runs that before its draft, so the publishing
  only pushes the image, unless it was started by hand.
- `action.yml` is [an action for the workflows of others](guides/github-action.md). It is a composite one:
  `scripts/action.sh` makes tyto's files and the outputs, and
  [run-release](https://github.com/sineferro/libhootl/blob/main/docs/guides/run-release.md) of libhootl fetches the
  release that `action.yml` names as its `version`, runs it and ends it. `action.yml` names that by the commit of a release of
  libhootl, which need not be the one in `go.mod`. `make test-action` plays GitHub's runner for it, and releases of
  its own, and fails if that commit is of no release. It needs Linux, node, curl and jq, and `LIBHOOTL=DIR` has it
  take a work tree of libhootl. `ci` uses it on GitHub too, on amd64 and arm64, with this commit's tyto as its
  `program`, and `.github/actions/nothing-left` fails that job if the action leaves anything.
- What tyto changes can break parliament, which runs it as a program, and compiles the client of the operator API and the reader
  of the inventory from the release of tyto that its own `go.mod` names. So `integration.yml` runs the tests with real nodes
  of [parliament](https://github.com/sineferro/parliament)'s latest release on this tyto, by `scripts/check-parliament.sh
  DIR`, where DIR has parliament's source. That holds the program at hand to the client of a release, and says nothing of
  what a change to the packages breaks. A change may break it on purpose, so branch protection does not require it, and a
  release does not wait on it. Where it is red, say in the pull request what parliament must change.
- It does the same for [owlet](https://github.com/sineferro/owlet), which reads the state port in a guest,
  and [cuckoo](https://github.com/sineferro/cuckoo), whose card is in a slot of the virtual machine. Each takes the other's latest
  release and its main branch, and `scripts/check-owlet.sh DIR` and `scripts/check-cuckoo.sh DIR` run the test that the project at
  DIR has for its own side. The scripts' headers list what they need.
- For [updraft](https://github.com/sineferro/updraft), in whose hall a tyto can stand, `scripts/check-updraft.sh DIR` runs the
  story of `TestStoryWithUpdraft` with DIR's program and example roost, its latest release and its main branch.
- `make cross` builds and vets every package, in both tag sets, for each unix tyto targets; `CROSS_OS=<os>` narrows
  it to one, and `CROSSVET=testhooks` vets the tagged set alone.

## Goldens and drift tests

Generated output is pinned by golden files in each package's `testdata/`, and the generated references in
`docs/reference/` by tests that compare them with the code. A change that moves one regenerates it with `-update`
(the table of commands is in the dev-workflow skill), and the diff is read line by line before it is committed. Every
golden test runs again without `-update`, and a golden that changes on the second run is a nondeterminism bug.

## How a change is checked

1. The tests for the change come first, each pinning a behaviour so it fails when that breaks, and each fails on an
   assertion before the code exists.
2. The change makes them pass in the changed packages and every package that imports them, with the tag and without it,
   and in the race detector.
3. `make lint spdx`, and `go vet` in both tag sets, exit 0.
4. Any gates file the change touched passes `make gate`.
5. Regenerated goldens have been read, and the files are plain ASCII with lines of at most 130 columns.

CI repeats the whole of it on the pull request. A test that fails now and then is a bug to fix, proved with
`-count=500 -run '^TestName$'`, not one to rerun.

[roost: development.md]: https://github.com/sineferro/roost/blob/main/docs/development.md
