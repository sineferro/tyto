# Contributing to tyto

Thanks for helping. Start with [the concepts page](docs/concepts.md), then read the package comment of the package you
want to change. [How it works, and why this way](docs/implementation-notes.md) says what the mechanisms you are most
likely to trip on guarantee, and what breaks if they are simplified. This page says what a change needs to be merged
and why.

You need Go 1.27, `make` and a unix system (Linux, macOS or a BSD). Windows is not supported.

## Keep real data out

BMC captures, recorded traces, identity maps and sanitizer keys hold real names, addresses, serials and secrets.

- Captures belong in your roost, not in tyto. A raw capture or trace is written only where git ignores it, so a run
  refuses to leave one inside a tyto checkout.
- Don't attach raw data to an issue or a pull request, and don't paste from it. If you think something leaks, describe
  it by where it is, what kind of value it is, and its length and shape, never the value itself. `docs/security.md`
  explains why.

## What tyto expects of a change

A pull request is complete: it includes the tests for what it changes, and CI passes. How you write them is up to you.
To see what we suggest to AI coding agents working on tyto (writing tests first, how to scope checks, and more), read
[`CLAUDE.md`](CLAUDE.md); take what helps.
A few things in tyto work differently from most Go projects, and a change has to respect them:

- **Time.** Code never reads the wall clock or uses `math/rand`. Time comes from libhootl's `clock` package, so tests can
  drive it: a test advances a `clock.Driven` once the code under test is waiting (`Driven.BlockUntil`), never by sleeping.
- **Wire bytes.** libhootl's `wire` package exists because `net/http` rewrites headers that tyto must replay byte for
  byte. Don't replace it with `net/http`.
- **Test hooks.** Tests run with the `testhooks` build tag, and again without it, as the release build has no hooks.
- **The release binary** links only the modules in `scripts/release-modules.txt`; a test enforces it.
- **Errors** use fixed words, are matched with `errors.Is`, and never quote their input. Exit codes come from
  roost's `exit`, and each command's help lists its own.
- **Formatting** that lint and the SPDX check enforce: plain ASCII, lines of at most 130 columns, and every `.go` file
  starting with `// SPDX-License-Identifier: BSD-3-Clause`.

### Case ids and gates

Some tests are gate cases: subtests named by a case id, such as `t.Run("T-CAP-042", ...)`, or scenarios of the test
roost that a case line names. The files under `testing/gates/` list them: a package line for a suite's Go cases, with
the packages they run in, and a case line for each case that scenarios carry. `make gate
GATES=testing/gates/<file>.txt` fails if a listed case is missing, duplicated, failing or run outside its packages, or
if a scenario that carries a case fails; `GATES` may name several files, separated by spaces, checked against one run
of the tests and one run of the scenarios. Every scenario of the test roost belongs to a case. A new case takes the
next free number in its suite; after changing a gates file, run `go test ./internal/dev/gatecheck`.

`make gate ROOST=<dir> GATES=<file>` runs the file's case lines on another roost's scenarios of those names, which is
how a roost with a real machine in it checks that machine against the same cases. A case that roost lacks scenarios
for is pending and does not fail the run.

### Machines differ in data, not code

A difference between machines belongs in a roost's data. New behaviour arrives as a capability named for what it does,
switched on and tuned from configuration, and shown working on an artificial machine in the test roost
(`testing/roost/`). Don't branch on a vendor, product or firmware level, and don't put a real product's values, a real
site or a non-public tool in code, tests, data or docs. The same goes for what gives one away without a name: an artificial
machine must not have the combination of behaviours of one real unit, nor a scenario the calls of one private tool in their
order.

Tests and docs use firmware images that anybody can download, and name no other. If another image showed you a gap, describe
the fix by what the image does, not by whose it is.

### Sources

Take facts from public sources only. Don't cite, quote or paraphrase a document that is marked confidential or that you got under
an agreement, even where a copy can be found. tyto is under BSD-3-Clause alone, so take facts from code under another licence,
and neither the code nor code generated from its definitions. A test may use something under the GPL or a similar licence only
as an outside dependency that is fetched when the test runs: don't vendor it, copy from it or commit data derived from it.

### Two repositories

What reads or makes the data is in [roost](https://github.com/sineferro/roost): the capture, record and sanitize tools,
the readers of a capture and a roost, and the format's reference pages. A change to one of those goes there. A change
that needs both, such as a new capability, starts in roost, and tyto then takes the release that has it. The clock, the wire
and the protocols that both build on are in [libhootl](https://github.com/sineferro/libhootl), on the same terms. To work on both
at once, join two checkouts in a Go workspace outside both, and commit neither a `replace` nor a `go.work`.
[`docs/development.md`](docs/development.md#two-repositories) has the steps, and those of taking a release of roost.

### Malformed input

tyto expects a BMC to malfunction, not to attack it, and it trusts the roost it is given. Code that reads what a BMC sent
bounds every input by count and by bytes, parses each kind of input one bounded way, never quotes input in an error,
and cleans up on every exit path. The one hard line: no real secret may leak from realistic BMC output. See
`docs/security.md`.

## Checks

CI judges each check by its exit code. Before a pull request, run:

```
make check                                   # lint, SPDX headers, tests with and without testhooks, race, scenarios
make gate-ci                                 # the gates files CI's unit run judges, listed as CIGATES in the Makefile
```

CI runs more: the build for every system, the tests of what starts QEMU with it under the reaper, and the emulation lanes,
which boot guests and firmware. Run `make cross`, `make reaper`, `make journeys` or `make emulation` where a change touches
what they cover; `make help` says what each needs.

`make scenarios` runs the test roost's scenarios; [`docs/guides/run-scenarios.md`](docs/guides/run-scenarios.md) says how to run
any roost's. `make fuzz` runs every fuzz target for a while; it is slow, so CI runs only their seeds, as ordinary tests.
[`docs/development.md`](docs/development.md) explains the test layers and make targets.

## Commits and pull requests

- Commit messages say what changed and why.
- Keep tyto self-contained: code, comments, docs and commit messages explain themselves rather than pointing at an
  outside document, ticket or planning note. Case ids are the exception.
- A pull request lists the case ids it adds or turns green.
