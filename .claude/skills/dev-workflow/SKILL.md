---
name: dev-workflow
description: Use when changing tyto's Go code, tests, goldens or gates files.
---

# Make a change in tyto

`CLAUDE.md` holds the rules and the full check list. This is the order to work in and the traps that cost a rerun.

## Find your way

- `go list -f '{{.ImportPath}}: {{.Doc}}' ./...` prints every package with its one-line purpose. Read the package
  comment of the one you change; `docs/architecture.md` has the layers, and depguard's rules in
  `.golangci.yml` say what each may import.
- `testing/` is test support: `roost` (the artificial test roost), `gates` (the gate case lists), `testdata` (public
  mockups only). Synthetic captures (`fixtures`), the scripted BMC (`stubbmc`) and the machines of the
  test roost (`machines`) come from roost's `testing/`.
- What reads or makes the data is in roost, a module of its own: `docs/development.md` lists what tyto takes from it.
- Goldens sit in each package's `testdata/`; the generated references sit in `docs/reference/`.

## Work in this order

1. Write the tests, positive and negative, and see each fail on an assertion, not on the build.
2. Implement until they pass.
3. Regenerate any golden the change moves, read its diff, and rerun without `-update` (below).
4. Run the checks scoped to what changed (below), then the gates files you touched.

## Scope the checks

Set `t` to each changed package's import path and build `PKGS` with the one-liner under "Verify by exit code" in
`CLAUDE.md`: the package and everything that imports it, tests included. Then:

```
go test -tags testhooks -count=1 $PKGS && go test -count=1 $PKGS
go test -tags testhooks -race -count=1 $PKGS
```

- `make test`, `make race` and `make gate` split the slow packages (`SHARDED` in the `Makefile`) across processes,
  balanced by `internal/dev/shard/times.txt`. A bare `go test -race ./...` runs each of them in one process
  and is far slower; use the make targets for whole-tree runs.
- `make test` trusts Go's test cache; `COUNT=1` reruns everything. `make gate` always reruns, unless `FROM=<file>` hands
  it a run to judge.
- Keep `TMPDIR` short (`/tmp` or a short directory under it). Some tests open a unix socket under `t.TempDir()`,
  and a long path fails them with "cannot listen on an address".

## The live lanes

What needs QEMU runs apart from `make test`, and `make help` says what each target needs. A test that needs an
emulator or an image skips without it, so a green `make test` says nothing of these:

- `make journeys`: the host journeys, with `TYTO_TEST_QEMU` naming an x86-64 QEMU; judged against `host-vm.txt`.
- `make emulation [JOURNEY=sdk|catalina|romulus|gb200nvl|cpld]`: the live tests of a controller run from its own firmware,
  with `TYTO_TEST_QEMU_ARM` naming the project's QEMU build (`docs/guides/emulate.md`) and each journey's variable
  (`make help`) its public image; judged against `emulated-live.txt`, then, for `sdk`, `make scenarios EMULATE=bmc`.
  `sdk` is the longest: `sdk-emulated` (`./emulated`, `./emulated/probe`), `sdk-power`, `sdk-flash` and `sdk-espi` (`./node`)
  and `sdk-scenarios` are its parts. CI runs two journeys at a time on a machine, by
  `make -k -j2 -O emulation-romulus emulation-cpld`. `scripts/fetch-emulation.sh` fetches the QEMU and the images.

Run the lane a change touches; without its emulator or image, say it was not run.

## The testhooks tag, both ways

- Tests run with `-tags testhooks`. Each package holds its own hooks: `hook_testhooks.go` (`//go:build testhooks`) with
  the setters tests call, beside `hook.go` (`//go:build !testhooks`), whose functions do nothing.
- The untagged build is the release build. Run the untagged tests too, and vet and lint both tag sets
  (`make lint` does). A test that needs a hook goes in a file tagged `testhooks`; one named `*_release_test.go` holds
  what only the release build does.
- `release_test.go` pins the modules the release binary may link (`scripts/release-modules.txt`).

## Goldens and drift tests

Regenerate only what the change moves, then `git diff` it and read every line before committing:

| What | Command |
|---|---|
| Machine schema | `go test -tags testhooks ./machine -run '^TestRoostSchema$' -update` |
| CLI and exit-code references | `go test ./internal/command -run '^TestReferences$' -update` |
| Operator document and encodings | `go test -tags testhooks ./operator -update` |
| Schema of GraphQL | `go test ./operator/graph -run '^TestSchemaIsWritten$' -update` |

The goldens of node, and that of what a start derives, each take their own flag:

```
go test -tags testhooks ./node -run '^Test(Start|Snapshot)Golden$' -start.update -snapshot.update
go test ./node/blueprint -run '^TestDeriveGolden$' -derive.update
```

- The schemas of a roost's files, `roost.md` and `capabilities.md` are in the roost repository, with their tests.
- `TestHelpIsWhatTheBinaryPrints` holds the CLI reference to the binary's help.
- Rerun each test without `-update`. A golden that changes on a second run is a nondeterminism bug.

## Gate cases

- Gate cases and their files are described in `CLAUDE.md` ("Test standards", "Verify by exit code"). The next free
  number in a suite:
  `git grep -ohE 'T-ACCT-[0-9]+' -- testing/gates '*.go' | sort -t- -k3n -u | tail -1`.
- After editing a gates file: `go test ./internal/dev/gatecheck`, then `make gate GATES=testing/gates/<file>.txt`. The
  gate fails unless every listed case ran and passed.

## Time and flakes

- Logic takes time from `clock`. In tests use `clock.NewDriven(epoch)`. Before `Advance`, call
  `BlockUntil(n, timeout)` so the code under test has armed its timers; advancing first is the classic flake.
- A flaky test is a bug. Fix it, then prove the fix with `-count=500 -run '^TestName$'` on that test alone.

## Depth

Scale tests and review to the change, by the last bullet of `CLAUDE.md`'s "Working with agents". Fuzz only a target
whose code changed: `go test -tags testhooks -run '^$' -fuzz '^FuzzX$' -fuzztime 2m -parallel 4 ./pkg`.

## Agents

An agent works in a scratch copy made by the recipe in `CLAUDE.md` ("Working with agents"), and branches there with
`git branch <name> && git symbolic-ref HEAD refs/heads/<name>`. Give it the packages it owns and the checks above.

## Done when

Every check in `CLAUDE.md`'s "Verify by exit code" exits 0 on the changed packages and their importers, both tag sets;
the gates files you touched pass `make gate`; every regenerated golden's diff has been read; the commit stages explicit
paths and cites nothing outside the repository.
