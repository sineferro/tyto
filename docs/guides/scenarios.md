# Write a scenario

A scenario is a client flow written as data: steps, the answers each must give, and values kept for later steps. One
engine runs it on every machine of a roost that has what it needs, so the same file checks a small fake machine and one
characterized from captures. This guide writes one, from a request to an operator act, and says what `tyto roost check`
refuses. [run-scenarios.md](run-scenarios.md) runs it. [roost.md][roost: roost.md#scenarios-scenariosyaml] lists every
key; [operator.md](operator.md) lists the acts.

A scenario sits in the roost as `scenarios/<name>.yaml`. The examples are the test roost's, `testing/roost/scenarios/`,
which are synthetic, and one more written here to show the pieces together.

## A first scenario

Start in the roost of [first-roost.md][roost: first-roost.md], or any roost with a machine. This scenario reads the system twice
and holds the second answer's `ETag` to the first's. It `needs` nothing, so it runs on every machine that has a `system`
role. Write `scenarios/etag-stable.yaml`:

```yaml
apiVersion: roost/v1
kind: Scenario
roles: [system]
steps:
  - session:
      login: admin
      requests:
        - {method: GET, path: "{system}", save: [{name: tag, header: ETag}]}
        - {method: GET, path: "{system}", expect: {headers: {etag: "{$tag}"}}}
```

```
$ tyto roost check /path/to/site
$ echo $?
0
$ make scenarios ROOST=/path/to/site
...
scenarios: etag-stable unit1 pass
scenarios: power-off unit1 pass
```

Change `{$tag}` to `other` and the run says
`scenarios: etag-stable unit1 fail: step 0 request 1 check 0: headers`: the failure names the check, never the value.
[run-scenarios.md](run-scenarios.md) reads such lines.

## The shape of a scenario

```yaml
apiVersion: roost/v1
kind: Scenario
needs: [reset]
roles: [system]
with: {computer: host}
machines:
  levels: {start: {bundle: b1}}
  media: {start: {bundle: b1}}
  pair: {start: {bundle: b1}}
steps:
  - session:
      login: admin
      requests:
        - {method: GET, path: "{system}", save: [{name: before, at: /PowerState}], expect: {at: {/PowerState: "On"}}}
  - name: hold
    operator: {act: machine-button-hold, body: {computer: "{computer}"}}
  - wait: {request: {method: GET, path: "{system}"}, expect: {at: {/PowerState: "Off"}}, polls: 10, every: 5s}
  - operator: {act: machine-button, body: {computer: nowhere}, expect: {status: 400}}
  - name: press-again
    operator: {act: machine-button, body: {computer: "{computer}"}}
  - wait: {request: {method: GET, path: "{system}"}, expect: {at: {/PowerState: {same: before}}}, polls: 20, every: 5s}
```

- `needs` names what a machine must offer: the capabilities its platform tree switches on, and features such as `relay`.
  A scenario runs on a machine that offers all of them. `reset` is the capability that lets a system be reset; see
  [capabilities.md][roost: capabilities.md].
- `roles` names the resources the scenario reaches, by the role the machine's family gives them. `{system}` is the
  family's `system` role, so the file is not tied to a path. `{root}` is the service root.
- `with` gives parameters. `{computer}` takes the value `host`, which a machine's entry in `machines` may override with
  its own `with`.
- `machines` gives a machine its own start and parameters. A machine whose platform tree has more than one bundle needs a
  `start` bundle, here or in the scenario's own `start`: nothing guesses it. This scenario starts three such machines on
  `b1`.
- `steps` run in order. At least one is needed, unless there is a `schedule`; `steps: []` is refused either way.

A `name` on a step is documentation: it is never printed, and it is a plain name, not a sentence.

## Steps

A step has exactly one of seven kinds: the six below, and `request`, a `session` of one request written short (see
[Say it once](#say-it-once)).

**`session`** logs in, sends requests and logs out on every way out. `login` is `admin` or `{user, password}`. Each request
has a `method` and a `path`, and may have a `body`, `match` (send `If-Match` with the ETag last read), `expect` and `save`.
A `body` written as `null` sends a JSON `null`, as `~` and `body:` with nothing after it do; leave the key out to send none.
A request with `each: {in: <saved list>}` repeats once per element, as `{item}`; see `boot-override.yaml` for it, patching
the boot override once for each target the machine listed.

**`wait`** polls a plain GET, the operator status with `operatorStatus: true`, or a command with `ipmi`, until its
`expect` holds. After each failed poll the node's clock moves by `every`, so a wait covers the time a model takes without
sleeping. `polls` bounds it, and `every` is needed when there is more than one. With `retry: N`, a wait whose polls run
out makes the step before it again, as it was written, and polls again, at most N times: `gofish-power.yaml` sends its
`On` again where a controller dropped it, as one may while a forced off is still under way.

**`operator`** acts on the node through the operator API: `{act: <operation id>, body: {...}, expect: {status: N}}`. The
act is one of the names in [operator.md](operator.md#the-calls), and the body is the one it takes. With no `expect`, the act
must succeed with its success status, any 2xx. With one it must answer exactly that status, so a refusal is
`expect: {status: 400}` or `{status: 409}`. A step that gets another status fails with it, and with the API's
[reason](operator.md#errors) where it gives one: `outcome 409 guest-console`. `relevel.yaml` stages a firmware version for
the next level:

```yaml
- operator: {act: machine-firmware, body: {component: bmc, firmware: image, slot: pending, version: "{next}"}}
```

and `provision-accounts.yaml` lets time pass for a lockout: `- operator: {act: clock-advance, body: {by: 31s}}`.

On a node whose host runs as a virtual machine (`make scenarios HOST=vm`) the clock is real, and nothing moves it.
There an operator's `clock-advance` waits out its whole `by` in real time, and a wait's poll that fails waits instead
for the machine to come to rest, never longer than `every`. At rest means that no transition is due and every host is
off or has finished its boot. A machine already at rest when the poll fails is waited on until it next changes, since
its guest may act at any time. On the simulated host both are the driven advance. A scenario that writes the console
(`machine-console-write`) or scales the clock (`clock-scale`), in a step or its schedule, is `n/a` there:
`step N: unoffered <act>`. So is a machine with no host for a VM to run
(`no host`), one with no drive to boot (`no drive`), and one whose host's console is not on the first serial port
(`console port`).

**`client`** runs a client tool the harness carries (`gofish`, `bmclib` or `redfishtool`) against the node and checks its
exit and what it fetched:

```yaml
- {client: {name: redfishtool, auth: basic, args: [Systems, -I, "{id}", reset, ForceOff], expect: {exit: 0}}}
```

With no `expect`, the client must exit 0. An `expect` that names no `exit` says nothing of the exit, so name one unless
either will do.

The harness fetches and pins each client on first use. `redfishtool` needs `python3`, and fetching needs the network; a
roost's scenarios fail when a client cannot be fetched.

A roost brings its own tools the same way, with `tool:` where a built-in has `name:`:

```yaml
- {client: {tool: probe, auth: basic, args: [get, "{system}"], expect: {exit: 0, at: {/PowerState: "On"}}}}
- {client: {tool: probe-text, auth: basic, args: [get, "{system}"], expect: {exit: 0, contains: ["PowerState="]}}}
```

The tool is a file `tools/<name>.yaml`: how it is built from the sources under `tools/<name>/` (or found, as a prebuilt
program pinned by its hash), the arguments of one run, and whether it prints `json` or `text`. The test roost's `probe`
is a small Go program, built with `go build` into the user's cache the first time a scenario runs it, and built again
only when its file or its sources change. `tyto roost check` reads tool files and never builds. The run gives the tool the
node's address through `{url}` or `{addr}`. It gives the login only as a file of mode 0600, `{"user": ..., "password":
...}`, named by `{login-file}` (or the token's bytes, by `{token-file}`), which is removed after the run: a login never
reaches the tool's arguments or environment. A tool that cannot be built fails its scenarios, and does not leave them
pending, since a failed build and an offline one look alike. A scenario that names a tool the roost lacks fails too. For
a `json` tool `at` and `captured` judge standard output; for a `text` tool `captured` judges it only with `bytes`; for
either kind `exit`, `contains` and `excludes` do, and so does `golden: <name>`, which holds standard output to the file
`goldens/<name>` of the roost, apart from the white space around either. roost's `docs/reference/roost.md` lists the
keys.

**`bundle`** moves the machine to another bundle of its platform tree, as a firmware update does:
`- bundle: {bundle: b2}`. `start` and `bundle` name bundles that the machine must have. The machine's switches for its
capture at a bundle are the ones the primary capture of its platform tree's set there names; a scenario does not name them.
The step makes the operator API's `level` act, which an `operator` step may also make by itself, `- operator: {act: level,
body: {bundle: b2}}`: the node keeps its address and its machine's state and loses its sessions. A machine with no
platform tree has no `level` act.

**`ipmi`** sends one command over [IPMI over LAN](ipmi.md) and judges the completion code and the bytes of the answer.
Its session is kept for the `ipmi` steps that follow it directly with the same login, level and suite, and any other
step ends it. The scenario has `ipmi` in its `needs`, so it runs only on a machine that serves IPMI. `ipmi-boot.yaml`
sets the boot flags over IPMI, reads them as the boot override over Redfish, changes that there, and reads the flags
back:

```yaml
- {name: PXE once in UEFI, ipmi: {login: admin, netFn: 0x00, command: 0x08, data: "05a004000000"}}
- {request: {login: admin, method: GET, path: "{system}",
    expect: {at: {/Boot/BootSourceOverrideEnabled: Once, /Boot/BootSourceOverrideTarget: Pxe}}}}
- {request: {login: admin, method: PATCH, path: "{system}",
    body: {Boot: {BootSourceOverrideEnabled: Once, BootSourceOverrideTarget: Hdd, BootSourceOverrideMode: UEFI}}}}
- {name: the disk once in UEFI, ipmi: {login: admin, netFn: 0x00, command: 0x09, data: "050000",
    expect: {length: 7, at: {1: "05", 2: {mask: "e0", equal: "a0"}, 3: {mask: "3c", equal: "08"}}}}}
```

Bytes are written as quoted hexadecimal digits, and a placeholder in them takes a text of such digits: a number is refused,
so write `with: {n: "30"}` for the byte 0x30. `netFn`, `command`, `suite`, `code` and `length` are numbers in plain decimal
or after `0x`. The keys of `at` are offsets into the answer's data, where 0 is the byte
after the completion code, and `mask` picks the bits that count. With no `code` the command must succeed, so a refusal is
`expect: {code: 0xc1}`. `save: [{name: id, at: 3, length: 1}]` keeps bytes as hexadecimal text, for `data: "{$id}02"` or a
test of a later step. `suite` is the session's cipher suite, 17 without it. A run of a scenario with a suite that tyto
[does not serve](ipmi.md#what-it-does-not-do) fails at the step that names it, as `suite`, before any step is run.

`level` is the session's privilege level, an administrator's without it. A machine may stop its IPMI channel below that, as
the test roost's `counted` does at an operator's, and refuses the login there: give each step the level its command needs.

A login that must be refused is a step that only logs in. It passes where the user, the password, the level or the suite is
not taken, and a node without room for a session, or one that does not answer, fails it. A wrong password counts toward the
account's lockout only where the family's [`lockout`][roost: roost.md#ipmi] says so, as one over Redfish always does:

```yaml
- {name: a wrong password, ipmi: {login: {user: "{user}", password: "{next}"}, level: user, expect: {login: refused}}}
```

A change that takes time is waited for as over Redfish:

```yaml
- wait: {ipmi: {login: admin, level: operator, netFn: 0x00, command: 0x01}, expect: {at: {0: {mask: "01", equal: "01"}}},
    polls: 60, every: 2s}
```

A protocol fault of IPMI reaches the commands that a step sends by itself too, Set Session Privilege Level (netFn 0x06,
command 0x3b) after a login and Close Session (0x3c): give the fault the `netFn` and the `command` it is for. A request
under an `ipmi-latency` fault waits on the node's clock, which no step moves while it waits for its answer, so the step
fails as `transport`.

### Expect, save and placeholders

`expect` on a request says what the answer must be: `outcome` (`ok`, `refused` or `not-found`), or a `status`;
`headers`, the value of each named header; `at`, a test of the value at each JSON Pointer; `captured`, that the body is
the capture's; and `excludes`, texts the body must not hold. A test in `at` is a scalar, `{equal: v}`, `{not: v}`,
`{oneOf: [...]}`, `{oneOf: {source: <row>}}`, `{has: v}` or `{same: <saved name>}`; an object or a list to compare with
is written `{equal: {...}}` or `{equal: [...]}`, and any other mapping is refused. A value may be `{source: <row>}`,
the value of a row of the operator status: the test is met by that value, text or a list, whole. `{oneOf: {source:
<row>}}` is met by any one element of a list row.

A request's `path`, and a wait's, may end in a query, written as a client writes it:
`{method: GET, path: "{system}?$select=Id,Name"}`. The node is sent that query, and a `captured` check of the path asks
the capture for that exact query, so a query the capture holds is read as a client would read it. A query is plain
printable ASCII with no space, `#` or second `?`; write a space as `%20`.

`headers` names a header without regard to case and gives the whole value it must have, after placeholders. A header
saved earlier can be held to, `null` says a header must not be sent, and a value is the text of one line or of several
joined with `, `, written with no space at either end:

```yaml
- {method: GET, path: "{system}", save: [{name: tag, header: ETag}]}
- {method: GET, path: "{system}", expect: {headers: {etag: "{$tag}", Retry-After: null, Content-Type: "application/json"}}}
```

`captured: {head: true}` holds the answer's status and head to the capture's, beside a body check
(`captured: {json: true, head: true}`) or alone, of the request's own path: status and head but for `Date`, framing
(`Content-Length`, `Transfer-Encoding` and `Connection: close`), and an ETag the node re-tags with a rewritten body.
Names match without regard to case, and any other header on one side only, or with another value, fails it. Neither a
client's run nor a `require`, which sends nothing, has a head to check. A failed check says only that it was a `headers`
or `captured` check and its place among the checks, which run in a fixed order with the headers sorted by name; it never
quotes a value.

`save` keeps part of an answer for a later step: a value at a pointer, a header (`ETag`, `Location` or `X-Auth-Token`), or
the whole answer. Name it with `{$name}` afterwards, as `provision-accounts.yaml` does with the `Location` of a new account:

```yaml
- {method: POST, path: "{$accounts}", body: {UserName: "{user}", Password: "{password}", RoleId: "{role}", Enabled: true},
   save: [{name: made, header: Location}], expect: {status: 201}}
- {method: DELETE, path: "{$made}", expect: {outcome: ok}}
```

A placeholder is a whole name in braces: `{root}`, `{item}`, a role, a parameter of `with`, or `{$saved}`. Nothing is
evaluated. A string that is exactly one placeholder takes the value's own JSON type, so `body: {BootOrder: "{order}"}`
sends a list when `order` is one.

### Say it once

A flow that reads the same thing over and over repeats its `expect`. `checks` names an expect once, and `expect: <name>`
puts it where it goes. A step that holds a single request in a session has a shorter form too: `request`, with the `login`
and the request's members side by side. `checks-short.yaml` is `checks-long.yaml` written with both:

```yaml
checks:
  up: {outcome: ok}
  named: {outcome: ok, at: {/Id: {not: null}}}
steps:
  - {name: read the system, request: {login: admin, method: GET, path: "{system}", expect: up}}
  - {name: read its id, request: {login: admin, method: GET, path: "{system}", save: [{name: id, at: /Id}], expect: named}}
  - wait: {request: {method: GET, path: "{system}"}, expect: up, polls: 1}
```

Both are plain substitution when the file is read: a `request` step becomes the `session` it abbreviates, keeping its
`name`, and a name becomes the check as written, so a run, its results and its failures are those of the long form.
A check's placeholders resolve where it is used, so a `{$name}` or a `same` in a check needs what an earlier step saved
at each place that uses it. An operator's `expect` takes no name. `tyto roost check` refuses a name no check has, a check
that nothing uses, a check that is a name, a `request` beside another kind in one step, and more than 64 checks or 16 KiB
of them.

### Schedule

`schedule` is what the node does to itself, ahead of the steps: operator acts, each with the time after the node is loaded
with it that it falls due, on the node's clock. The steps then advance the clock and probe, and the schedule does the
acting:

```yaml
needs: [reset]
roles: [system]
with: {feed: feed-a}
schedule:
  - {after: 1m, act: machine-ac-loss, body: {feed: "{feed}"}}
  - {after: 5m, act: machine-ac-restore, body: {feed: "{feed}"}}
steps:
  - operator: {act: clock-advance, body: {by: 2m}}
  - {client: {tool: probe, auth: basic, args: [get, "{system}"], expect: {exit: nonzero}}}
```

The harness loads the entries before its first step; `tyto serve --scenario` loads them when it starts (see
[serve.md](serve.md#serve-a-scenarios-start)). Both go through the node's own schedule, which is what `schedule-add` of
[operator.md](operator.md#schedule-an-act) adds to, so an entry is held to the same rules there. An `after: 0s` entry is
made at once, before the first step, in file order; the others fall due as the node clock runs, an advance included. An
entry is an `act` and the `body` it takes, with `{root}`, roles and `with` filled as a step's are, a machine's own `with`
over the scenario's. `{$name}` and `{item}` are refused: nothing has been saved when the schedule is loaded. The schedule
is the scenario's, not a machine's, and a `start` in `machines` only picks the bundle the node begins on. A scenario with a
schedule and no steps is a mock for `serve`, and a run reports it as not applicable.

An entry may not name `clock-advance`, `schedule-add`, `schedule-clear` or `restore`, and an act that needs a capability
(`desync-arm`, `update-expect`, `update-refuse`, `update-stall`, and the acts that clear them) needs it in `needs`, as it does in a
step, including the
act a `schedule-add` step holds. A failed entry does not stop the run: the node counts it in `scheduleFailed` of its
status, and a scenario can read it there.

A surface's life can be scheduled the same way, with `needs: [surface-life]`. `surface-crash.yaml` of the test roost
crashes the Redfish service a minute in, for a minute, while a client polls it:

```yaml
needs: [surface-life]
schedule:
  - {after: 1m, act: surface-set, body: {controller: bmc, surface: redfish, state: crashed, for: 1m}}
steps:
  - {client: {tool: probe, auth: basic, args: [--timeout, 5s, get, "{system}"], expect: {exit: 0}}}
  - operator: {act: clock-advance, body: {by: 90s}}
  - {client: {tool: probe, auth: basic, args: [--timeout, 5s, get, "{system}"], expect: {exit: nonzero}}}
  - operator: {act: clock-advance, body: {by: 2m}}
  - {client: {tool: probe, auth: basic, args: [--timeout, 5s, get, "{system}"], expect: {exit: 0}}}
```

`surface-load.yaml` does it with no schedule: the machine's own trigger hangs the service when a client polls it too
fast, and the scenario reads the stuck state in the operator status before the clock lets it recover. Each is held by a
step that fails when the crash or the trigger does not happen.

### Require

`require` is a list of read-only checks run before the steps. A machine that fails one is left out as not applicable,
rather than failed. `relevel.yaml` runs only where the machine's image reports its first level.

## What `tyto roost check` refuses

`tyto roost check` reads each scenario against the roost, and holds each operator step and each entry of a schedule to
the operator API as a node serves it, with no node running. A refusal names the file, the place in it where a rule of the
format is broken, and one cause, and exits 4:

```
$ tyto roost check site
tyto roost check: scenarios/t.yaml is not a valid scenario: /needs/0: a need this build does not know
tyto roost check: scenarios/t.yaml is not a valid scenario: /steps/0/request/path: a placeholder that is no
  parameter and no role of the scenario
tyto roost check: scenarios/t.yaml is not a valid scenario: /steps/0/request/path: a placeholder of a name saved
  by no earlier step
tyto roost check: scenarios/t.yaml is not a valid scenario: /steps/0: a step of more than one kind
tyto roost check: scenarios/t.yaml is not a valid scenario: /steps: no steps
tyto roost check: scenarios/t.yaml is not a valid scenario: /steps/0/name: a step name that is not a name
tyto roost check: scenarios/t.yaml names a role no family has
tyto roost check: scenarios/t.yaml names a machine the roost does not have
tyto roost check: scenarios/t.yaml names a bundle a machine that would run it lacks
tyto roost check: scenarios/t.yaml step 0 is refused: the operator API does not take it: it has no such act; a later
  release may
tyto roost check: scenarios/t.yaml step 0 is refused: the operator API does not take it: the act refuses the body; a
  later release may take it
tyto roost check: scenarios/t.yaml step 0 is refused: the operator API does not take it: the act never answers the
  status expected; a later release may
tyto roost check: scenarios/t.yaml schedule 0 is refused: the operator API does not take it: the schedule refuses the
  act, the wait or the body; a later release may take it
tyto roost check: scenarios/t.yaml is refused: it asks what the simulator cannot do: /steps/0/ipmi/suite: a cipher
  suite that tyto does not serve
```

Each of these came from one mistake in a copy of the test roost: a `needs` of `bogus`, a `{bogus}`, an unsaved
`{$name}`, a step of two kinds, `steps: []`, a sentence as a `name`, a role no family names, a machine under `machines`
that is not there, a `start` bundle `zz`, an act `machine-bang`, a `clock-advance` of `25h` (as an extra body member or
a missing one is refused), and an `expect` of status 418. The last line but one is an entry of a `schedule`
that makes a `clock-advance`; one whose act is no act at all is told as a step's is. The last is a `suite` of 4. A step's or entry's index counts from 0, and a
place leaves out what the file names itself, such as a parameter: `/with` is one of them.

A machine with no platform tree has no `level` act, so a scenario that such a machine would run may not make one, as a
step, as an entry of its `schedule` or as the act a `schedule-add` step holds:

```
tyto roost check: scenarios/t.yaml names a level act a machine that would run it cannot take
```

An operator step's `expect` must name a status the act documents. `expect: {status: 418}` is refused and
`{status: 409}` is not. A body is judged by its values when every value is known, and by its member names alone when one
is a saved value.

A mistake in an `ipmi` step is refused in the same way. A key that a step does not have and a value of the wrong type, such
as a text where a number goes, name the file alone, as they do in any step:

```
tyto roost check: scenarios/t.yaml is not a valid scenario: /steps/0/ipmi: an ipmi command in a scenario that
  does not need ipmi
tyto roost check: scenarios/t.yaml is not a valid scenario: /steps/0/ipmi/netFn: a netFn that no request has: it
  is even, and 0x00 to 0x3e
tyto roost check: scenarios/t.yaml is not a valid scenario: /steps/0/ipmi/expect/at: a test of bytes past the end of the answer
```

`check` does not run anything, so it does not say whether a scenario would pass. It also does not refuse a scenario that
no machine can run, a `needs` that is spelt correctly but offered nowhere: the runner does.

## Run the scenarios

`make scenarios ROOST=/path/to/site` runs each scenario on each machine of the roost that offers what it needs, and
`make gate ROOST=/path/to/site GATES=<file>` holds the roost to a gates file's cases. [run-scenarios.md](run-scenarios.md)
says how to read their output and what they need. The same file runs on a machine that holds a real unit's capture, so a
flow written against the test roost is the first check of the real one.

## Where next

- [roost.md][roost: roost.md#scenarios-scenariosyaml] lists every key of a scenario and of each step.
- [operator.md](operator.md) lists the acts a step may take.
- [run-scenarios.md](run-scenarios.md) runs them, on a roost's machines and against a gates file.
- [first-roost.md][roost: first-roost.md] writes a first scenario for a roost built from nothing.

[roost: capabilities.md]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md
[roost: first-roost.md]: https://github.com/sineferro/roost/blob/main/docs/guides/first-roost.md
[roost: roost.md#ipmi]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#ipmi
[roost: roost.md#scenarios-scenariosyaml]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#scenarios-scenariosyaml
