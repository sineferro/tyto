# tyto

tyto is a hardware-out-of-the-loop (HOOTL) kit for out-of-band management and the machines behind it. The Redfish API is its
first and deepest surface. It is vendor- and workflow-agnostic: what makes one machine differ from another is data,
held in roosts (repositories of families, sanitizer rule files, platform trees, machines, scenarios and captures),
never code in tyto. Module `github.com/sineferro/tyto`, Go 1.27, unix only (Linux, macOS, the BSDs). Windows is out of
scope and settled: no Windows code paths, shims, CI, install notes or review findings.

What reads and makes the data is in roost, `github.com/sineferro/roost`, which tyto imports and which never imports tyto:
the capture, record and sanitize tools, the formats, and packages such as `yamlfile` and `exit`. What any program needs that
stands in for hardware is in libhootl, `github.com/sineferro/libhootl`, which imports neither: the clock, HTTP/1.1 byte for byte
(`wire`), IPMI over LAN (`rmcp`), what runs a QEMU (`child`) and a client of its monitor (`qmp`), the devices of an emulated
controller's buses and the rest. A change to one of them is made there. To work on several, use a Go workspace outside them;
never commit a `replace` or a `go.work`.

Read `docs/concepts.md` first, then the package comment of the package you are changing. `CONTRIBUTING.md` is the human
version of the rules below. Rules for this machine alone, if any, are in `CLAUDE.local.md` (git-ignored); read it too
when it exists.

## Raw data (hard rules)

A BMC capture, a recorded trace, an identity map and a sanitizer key hold real names, addresses, serials and secrets.

- Never read, list, grep, copy, upload or commit raw data. Raw data is:
  - anything under a `captures/raw/` directory: a roost's, or one a run made at a work tree's root;
  - any directory holding an `UNSANITIZED` marker file;
  - any file marked by an `<name>.UNSANITIZED` file beside it, such as a `--metrics-out` output;
  - any other git-ignored path: `--out`, `--emit-map`, `--trace-out` and `--metrics-out` accept any ignored path;
  - an identity map (`--emit-map` output) and a sanitizer key file;
  - an accounts file (`local/` is git-ignored for it);
  - any further path `CLAUDE.local.md` names.
- A sanitized capture is not yet safe: it is safe once its report has been read and `tyto capture verify` exits 0.
  Captures live in a roost, never in tyto. A code owner approves any change under `testing/roost/` (`CODEOWNERS`).
- `testing/roost/` holds only invented values. The public mockups of DMTF are in libhootl.
  Fixtures the tests build from a seed are never committed.
- Errors, logs, test failures and reports describe a possible leak by location, class, length and shape, never by
  its value.
- Nothing in tyto names a real vendor's product, a real site, a real unit or a client tool that is not public. Tests
  ask the machine under test for its values instead of writing a vendor's literals.
- That holds for shapes too. An artificial machine is not a real one with its names taken out: never give it the combination of
  behaviours that one real unit shows, nor an OEM member, a header quirk or a rule copied from a private roost, which can tell
  its vendor without a name. Invent another that tests the same thing, and spread behaviours over several machines. Write a
  scenario from what DMTF or a public manual specifies, not as the sequence of calls that one private tool makes. What a public
  implementation or client does may be used.
- Take facts from public sources only, and never cite, quote or paraphrase a document marked confidential. Take facts, and no
  code, from sources under another licence, nor code generated from their definitions: tyto is under BSD-3-Clause alone. A source
  under the GPL or a similar licence serves a test only as an outside dependency fetched when the test runs.
- Agents push or change a remote only when the user asks.

## Verify by exit code

Judge every check by its exit code under `set -euo pipefail`. Never grep output for "PASS" or "ok".

```
test -z "$(gofmt -l .)"
go vet ./... && go vet -tags testhooks ./...
make lint spdx
go test -tags testhooks -count=1 $PKGS && go test -count=1 $PKGS     # untagged too: the release build's own tests
go test -tags testhooks -race -count=1 $PKGS
make gate GATES=testing/gates/<file>.txt                               # a gates file; several, space-separated, share one run
make gate ROOST=<dir> GATES=<file>                                     # only its case lines, on another roost's scenarios
go test -count=1 ./internal/dev/gatecheck                              # after changing any gates file
scripts/release-mutants.sh                                             # after changing a !testhooks file
make reaper                                                            # after changing internal/qemu: every QEMU under the reaper
```

Plain ASCII in the files a change touches, checked so that a grep that cannot run does not pass:

```
pat=('*.go' '*.md' '*.yaml' '*.txt' '*.sh' Makefile)
files=$(git diff --name-only --diff-filter=d main -- "${pat[@]}"; git ls-files -o --exclude-standard -- "${pat[@]}")
[ -z "$files" ] || { rc=0; LC_ALL=C grep -nP '[^\x00-\x7F]' $files || rc=$?; test $rc -eq 1; }
```

- A gates file has two kinds of line. A package line, `NAME ./pkg [./pkg...]: T-X-001, T-X-003..006`, names a suite's Go
  cases and the packages they run in. A case line, `NAME T-X-007: scenario [scenario...]`, names one case that the
  scenarios carry, by their names in the test roost. An id has one carrier, never both. `make gate` runs the suites, and
  the scenarios the case lines name on the test roost, and judges each file against both; it runs `tools.txt` by
  default. CI judges `tools.txt`, `replay.txt`, `model.txt`, `telemetry.txt`, `ipmi.txt`,
  `host.txt` and `emulated.txt` with one `make gate-ci FROM=<file>`, which takes the Go cases from the uncached tagged pass
  of `make test COUNT=1 JSONDIR=<dir>` (`<dir>/test-hooks.json`) instead of running them again. `make gate ROOST=<dir>`
  runs only the case lines, on that roost's scenarios of those names: a case whose scenarios the roost lacks is pending,
  which does not fail it, and a failing one fails. A scenario of the test roost that no case line of the CI files names
  fails `go test ./internal/dev/gatecheck`. `host-vm.txt` holds the cases only the host journeys carry, which need QEMU;
  `make journeys` judges it, and `make gate-ci` does not. `emulated.txt` holds the cases of a controller that runs
  its own firmware which need no emulator, and `make gate-ci` judges it too; `emulated-live.txt` holds those only the
  live tests carry, a suite for each journey or part of one, which need QEMU and the public images and which
  `make emulation` judges.
- `$PKGS` is each changed package `$t` (its import path) and every package that depends on it, directly or not, tests
  included:

  ```
  { echo $t; go list -test -f '{{if .ForTest}}{{.ForTest}}{{else}}{{.ImportPath}}{{end}} {{join .Deps " "}}' ./... |
    awk -v p=$t '{for(i=2;i<=NF;i++) if($i==p){print $1;break}}'; } | grep -v '\.test$' | sort -u
  ```

- `make check` runs before a merge, not on every change. It is all that CI runs, the gates of `make gate-ci` and `make reaper`
  among it, but what needs a container, a virtual machine or firmware, which it names at its end. CI runs on a pull request
  and once for each commit that `main` gets, never for another branch. `ci.yml` has all that is required, on as few machines as
  keep it no longer than its longest test, each named by its group: `lint` (also `make cross`), `unit / tests` (`make test`,
  whose untagged pass runs only the tests the tag leaves out, `make gate-ci` judged from its tagged pass, and `make reaper`),
  `unit / race` (only the packages whose test binaries start goroutines and those `RACEALSO` names, with every e2e package named
  there or in `RACESKIP`), and `functional` (`make dist`, the image, the action and `make journeys` on amd64, all but the
  journeys on arm64, and the emulation on three machines). Its last job, `ci`, judges them all and is the one required check.
  `integration.yml` has the neighbours, and is not required. A release, which a pushed tag starts, re-runs none: its commit must
  be on `main` and `ci` must have passed there. It builds the seven binaries once with its version stamp, and puts them, with an
  SBOM and an attestation each, on a draft release, which the owner publishes.
- A file only the release build compiles (`!testhooks`) is pinned by the untagged pass alone. `scripts/release-mutants.sh`
  breaks each such file in a copy of the tree and fails unless `make test-release` catches every break: run it when a
  `!testhooks` file changes, and give a new release file a mutant there.
- Fuzz only the targets whose code changed: `go test -tags testhooks -run '^$' -fuzz '^FuzzX$' <pkg>`. `make fuzz` runs
  every target and is for milestones. Seeds always run as ordinary tests.
- A flaky test is a bug. Fix it, and prove the fix with `-count=500` on that test alone (`-run`).
- Report exit codes, not "green". Whoever merges reruns the checks.

## Code standards

- Tight code: no slop, no API without a caller, no knob nothing sets.
- Standard library first, then the de facto library for the job: Cobra (only in `internal/command` and roost's
  `cli`), `log/slog`, `os.Root`, `go.yaml.in/yaml/v3` through roost's `yamlfile`. Custom code needs a stated reason, as
  libhootl's `wire` has: `net/http` canonicalises headers and hides the bytes tyto must replay. Avoiding a dependency is
  not a reason.
- The release binary links only the modules in `scripts/release-modules.txt`; `release_test.go` enforces it.
- No wall clock and no `math/rand` in logic. Time comes through libhootl's `clock` package. In tests use `clock.Driven` for
  anything that takes a clock, and `testing/synctest` only to bound a timer that cannot be injected.
- Vendor-neutral core: a difference between machines is a difference in roost data. New behaviour arrives only as a
  capability named for what it does, switched on and parameterised from config, proved on an artificial machine in
  the test roost (`testing/roost/`). Never a branch on a vendor, product or firmware level.
- The test roost is a copy of roost's with files of tyto's own, which `testing/local/local_test.go` lists. A file of the copy
  is changed in roost.
- New inputs are roost's formats or tyto's own.
- Comments:
  - Doc comments state an exported item's contract: what it does, what it promises, what it hides.
  - Other comments say why, for choices a reader would not guess.
  - Never narrate how the code works.
- Errors: package sentinels in fixed words, matched with `errors.Is`, never quoting input. Exit codes come from
  roost's `exit`: 0 to 5 shared by every command, 6 to 9 left to a program a command runs, and a tool's own from 10 up,
  defined beside the code that stops with them and listed in the command's help.
- Plain ASCII in code, comments and docs (no em dashes, curly quotes or arrows) unless the character is test data.
  Lines at most 130 columns (`lll`, tab width 4). Every `.go` file starts with `// SPDX-License-Identifier: BSD-3-Clause`.

## Test standards

- Tests first: write the cases, see them fail, then implement.
- Every behaviour has a test that fails when it breaks: a positive one, a negative one, or both where each catches
  something the other misses. No near-duplicates.
  Where a unit test and an end-to-end test pin the same behaviour, keep the cheaper one that still fails when it breaks.
- Tests that boot a guest or a firmware are few whole journeys, without a positive and negative pair for each behaviour: the
  negative cases are unit tests that replay what an emulator said.
- No test passes on a stub's zero values.
- No tautological test: a test pins behaviour a reader or client relies on, not the code's shape or incidental values.
- A gate case is a subtest named by its case id, `t.Run("T-CAP-042", ...)`, or a case line naming the scenarios that
  carry it, and is listed in a `testing/gates/` file; `go test ./internal/dev/gatecheck` fails for one that is not. Case
  ids appear only there and in pull request descriptions. A new case takes the next free number in its suite.
- A case whose fixture is missing is written anyway and reports pending (a skip whose message starts `PENDING`); it is
  never silently skipped.
- The tests of `x.go` are in `x_test.go`, or `x_<aspect>_test.go`. `x_internal_test.go` is only for tests that need the
  package's own names where `x_test.go` is an external test (`package p_test`).
- Tests run with `-tags testhooks`. Hooks never reach the release build.
- Test helpers never take names the implementation would naturally use (`session`, `usage`); prefer `login`,
  `wantUsage`. Tests share the package.
- Wait on events, never on time. Advancing a driven clock before the code under test reaches its wait point is the
  classic flake: wait with `Driven.BlockUntil` for the timer to be armed, then advance. Add a hook where no event exists.
- Parsers, decoders, encoders and guards have native fuzz targets (`testing.F`) seeded from their table cases.
  Findings stay as seeds under `testdata/fuzz/`.

## Malformed input

The threat model: a BMC malfunctions; it is not an adversary. A roost is trusted: its author is the site that runs it.
Defend against what a broken BMC does: huge or endless bodies, malformed JSON, odd headers, hangs. Crafted input aimed
at the sanitizer (tokens shaped like its markers, input built to defeat its recall, CPU traps) is out of scope. The
hard line: no real secret leaks from realistic BMC output. A review looks for that, and for a broken BMC hanging or
exhausting a run.

- Errors and logs never quote input bytes; they use a fixed vocabulary, locations and counts.
- Stream bodies under a size cap. Bound every input per item, per link and in total, by count and by bytes: a count
  cap alone once let a chain of large links exhaust memory.
- One bounded parse path per kind of input: hand-written YAML through roost's `yamlfile`, bodies through the strict
  JSON decoder. A second, unbounded decode path, snapshots included, is a hole.
- Logout and cleanup run on every exit path, panics included (deferred).
- A run removes only what it made itself, never a parent it found missing. Raw output is never served and never
  loses its marker except by a clean sanitize, or for a stamped trace output, a clean `record verify`.
- Fixture builders apply exactly the rules the tool applies, or the fixtures lie.
- For a memory finding, measure peak RSS before and after the fix.

## Commits

- tyto is self-contained. Code, comments, docs, file names and commit messages never cite documents outside this
  repository, decision numbers, requirement ids, planning phases or PR numbers. Case ids are the one exception, as
  subtest names and in gates files, and a pull request description may list them. Write the reason itself, in tyto's
  own terms.
- Stage explicit paths. Never `git add -A`, `git add .` or `commit -a`.
- One change per commit, its message saying what changed and why.

## Working with agents

- An agent works in its own scratch copy, never in this repository. Raw output can sit at any git-ignored path
  (`--out`, `--emit-map` and `--trace-out` accept any), so the copy leaves out every ignored path, not a list. The
  patterns are anchored, or an ignored `local/` would also drop `testing/local/`:
  `rsync -a --exclude-from=<(git -C <this repo> ls-files -oi --exclude-standard --directory |`
  `sed 's|^|/|') <this repo>/ <scratch>/tyto/`, plus an `--exclude` for each path `CLAUDE.local.md` names. Never
  `git archive`.
- In a copy, never run `git checkout`, `switch`, `stash`, `reset`, `restore`, `clean` or `rebase`: an older revision
  can bring back files the copy left out. Read old versions with `git show <rev>:<path>`. Branch with
  `git branch <name> && git symbolic-ref HEAD refs/heads/<name>`, which starts the branch at the copy's HEAD.
- Searches name their paths (`git ls-files -- controller internal node ...`, explicit package directories). Never a
  whole-tree `grep -r` or `git grep` that relies on an exclusion.
- Stop only the processes you started, by PID. Never `pkill` or `killall`.
- Never run `cd` into this repository from a backgrounded command, and leave no files in it.
- Brief an agent fully: it knows only its prompt. Give it these rules, the scratch directory, the copy recipe, the
  packages it owns and the checks it must pass. Tell it Windows is out of scope.
- Two agents never edit the same file at once. `node` is one test binary: run its tests one at a time.
- Never trust an agent's "green": rerun its checks by exit code.
- Depth scales with the change: a trivial change (Makefile, wrapping, doc tweak) needs only the checks; contained
  logic needs tests first and one review; a new tool, parser, anything guarding raw data, and concurrency get tests
  first, a proof that they can pass, a mutation pass, fuzz targets and an adversarial review before and after the
  implementation.
