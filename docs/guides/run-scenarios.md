# Run tests

This guide runs tests with tyto: a roost's own scenarios on its machines, a gates file against a roost, and tyto's own
tests. The scenarios are written as [scenarios.md](scenarios.md) says. To make the roost they run on, read
[first-roost.md][roost: first-roost.md].

## What you need

- A checkout of tyto, Go and `make`. The scenario runner is part of the checkout, and `make` runs it from there against
  any roost you name with `ROOST=`. Run the commands below from the checkout's root.
- `python3` and the network, but only for a scenario that runs a client tool (`client:` steps). The harness fetches and
  pins each client the first time. A client that cannot be fetched leaves the scenarios that use it pending, and
  `make scenarios` exits 2 on them (see below). A roost whose scenarios hold no client step needs neither.

The examples run on the roost [first-roost.md][roost: first-roost.md] builds, at `/path/to/site`, and on tyto's own artificial
test roost, `testing/roost`.

## Check the roost first

```
$ go build -o tyto .
$ ./tyto roost check /path/to/site
roost sha256:5f0c...e1
$ echo $?
0
```

`tyto roost check` reads every file and judges it against the rest of the roost, but runs nothing. `make scenarios` does it
first and stops if it fails. Its first line is the roost's content digest, which moves with any edit to the roost's own
files; [roost-check.md](../reference/roost-check.md#output-and-exit-codes) says what it covers. `make scenarios` and
`make gate` name the roost by the same digest at the head of their reports, with `git describe` of the roost beside it
as its revision where the roost is a git work tree of its own, or the label `ROOST_REVISION=<label>` gives. After the
results they name each sanitized capture of the roost the run's nodes served, by name and digest, in lines `scenarios:
served <name> sha256:<hex>`.

## Run a roost's scenarios

```
$ make scenarios ROOST=/path/to/site
...
scenarios: power-off unit1 pass
```

Without `ROOST=` it runs the test roost. Each scenario runs on each machine of the roost that offers what the scenario
`needs`. Each such pair runs against the harness's own node. Pairs run in parallel, one worker for each processor, and
their lines come out in name order. A line is `scenarios: <scenario> <machine> <result>`:

- `pass`: every step held.
- `n/a`: the scenario does not apply to the machine, because the machine lacks a `needs` or a role it names (`needs or
  roles`), or a `require` check did not hold.
- `pending`: the scenario could not be run yet, as in `pending: client unfetched` when a client tool could not be
  fetched. It is not a pass.
- `fail`: it names the step, the request and the check by their indexes, and the kind of check that failed, and never a
  value the node answered. A scenario that waited too long reads `step 1 check 0: wait bound`. An `operator` step whose act
  was not answered as expected gives the status and the API's [reason](operator.md#errors), as in
  `step 1: outcome 409 guest-console`.

A scenario that passes on no machine fails, and so does a roost with no machines or no scenarios: write the machine
before the scenario that needs it. `make scenarios` exits 0 when every line is `pass` or `n/a`, and nonzero otherwise,
`pending` included
(`make` reports the failure as exit 2). Judge it by the exit code, not by looking for `pass` in the output:

```
set -e
make scenarios ROOST=/path/to/site
```

A failure that depends on the order the pairs ran in can be reproduced by running them one at a time:

```
GOMAXPROCS=1 make scenarios ROOST=/path/to/site
```

To find what a failure means, read the scenario step the line names, counting from 0, then serve the machine and make
the same requests by hand, as [test-a-tool.md](test-a-tool.md) shows.

## Judge a roost against a gates file

A **gates file** lists named cases and says which scenarios carry each. A case line is `NAME T-X-001: scenario
[scenario...]`: a case id, then the scenarios of the roost that carry it. `make gate` with a `ROOST` runs the scenarios
the file names and judges each case:

```
$ cat site-gates.txt
# one case, carried by one scenario
SITE T-X-001: power-off
$ make gate ROOST=/path/to/site GATES=/path/to/site-gates.txt
...
T-X-001	pass	machines=unit1 (roost's own)
gatecheck <version>: 1 of 1 gate cases passed, 0 not run on a roost
passed	power-off
gatecheck <version>: survey: 1 scenarios passed, 0 cases lacking scenarios, 0 scenarios no gates file names
```

- A case passes when the scenarios that carry it pass, and its line names the machines they passed on.
- A case whose scenarios the roost does not hold is **pending** and does not fail the run: the scenario is `absent`.
  A case whose scenario cannot run because a client tool could not be fetched is pending too, so a gate passes then.
  Pending means the roost has not been held to that case, so read the summary line as well as the exit code. A failing
  scenario fails the run.
- Only the roost's own scenarios run, never tyto's. `(roost's own)` after the machines says the roost's file of that
  name is not tyto's own test roost's file, because it differs or tyto has none of that name.
- Only the case lines run: a roost's run never runs the Go cases of a file.

After judging, the run surveys the roost over every gates file named: a `passed` line for each scenario of the roost
that passed, a `lacks` line for each case with the scenarios it names that the roost does not hold, and an `unnamed`
line for each scenario of the roost that no gates file names, so no case judges it. The survey judges nothing: the
cases alone decide the exit code.

Name tyto's own files, such as `GATES=testing/gates/model.txt`, to hold a roost with a real machine in it to the same
cases as the test roost: what it does not carry is pending, and what it carries must pass.

## Run tyto's own tests

These are for a change to tyto; [development.md](../development.md) explains each layer.

```
make test                                 # every test, with the test hooks and without them
make race                                 # the tests under the race detector
make scenarios                            # the test roost's scenarios, as above
make scenarios HOST=vm                    # the journey scenarios, on hosts run as virtual machines (needs TYTO_TEST_QEMU)
make journeys                             # the host journeys in a real QEMU, then make scenarios HOST=vm
make scenarios EMULATE=bmc                # the scenarios that state nothing of the simulation, on BMCs run from an image
make emulation                            # the live tests of a controller run from its own image, then EMULATE=bmc
make gate GATES=testing/gates/tools.txt   # one gates file: its Go cases and the scenarios its case lines name
make check                                # lint, spdx, test, race and scenarios: what to run before a merge
```

`HOST=vm` and `make journeys` need `TYTO_TEST_QEMU` to name a QEMU program and boot a guest built from a pinned kernel;
[host-vm.md](host-vm.md#test-against-it) says what they run.
`EMULATE=bmc` and `make emulation` need `TYTO_TEST_QEMU_ARM` to name the project's QEMU build for Arm and
`TYTO_TEST_BMC_IMAGE` a public firmware image. `make emulation JOURNEY=sdk` runs only what boots that image, and
`sdk-emulated`, `sdk-power`, `sdk-flash`, `sdk-espi` and `sdk-scenarios` are its parts. Each other `JOURNEY` needs its own
image instead, and `make emulation` without `JOURNEY` all five; `make help` names their variables. [emulate.md](emulate.md)
says what that QEMU is.
`make check` needs `python3` and, the first time, the network, for the clients its scenarios run. `make help` lists every
target. Judge each by its exit code.

## Where next

- [scenarios.md](scenarios.md) says how to write a scenario, and what `tyto roost check` refuses in one.
- [test-a-tool.md](test-a-tool.md) serves a node so that a tool of your own can be tested against it.
- [cli.md](../reference/cli.md) and [exit-codes.md](../reference/exit-codes.md) list the commands and their exit codes.

[roost: first-roost.md]: https://github.com/sineferro/roost/blob/main/docs/guides/first-roost.md
