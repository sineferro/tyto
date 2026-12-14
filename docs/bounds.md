# Bounds

tyto reads what a BMC sends, and later what a capture, a trace or a roost holds. This page lists every bound it
holds those inputs to, by count and by bytes: the value, the constant or setting it comes from, and what happens past
it.

## The model

A BMC can malfunction: a body that never ends, broken JSON, links without end, headers by the thousand, or silence on
an open connection. tyto treats it as broken, not as an attacker, and trusts the roost and the operator. The threat
model, and the rules that follow from it, are in [security](security.md#threat-model). The hard line is that no real
secret leaks from realistic BMC output.

Values are cited by the constant or setting that holds them, `package.Name`. A lower-case name is unexported and is
found in that package's sources. "Exit N" is the command's exit code.

A bound on YAML nodes is checked twice. Before a file is parsed, a pass over its bytes counts the nodes its structure
could hold, and a file whose count, with what the reader's earlier files already took, is past the bound is refused
unparsed. The count never falls short of the nodes the parser builds, and on a file written one entry to a line it is
close to them; flow forms, `{a: 1, b: 2}` and `[1, 2]`, count up to about twice the nodes they hold, so a reader shared
by several files can refuse a later one written in flow forms though the nodes it holds would fit. The pass does not
tell a scalar or a comment from structure: each `,`, `{`, `?` and `[`, and each `: `, counts wherever it stands, inside
a quoted string or after a `#` too. So a file that holds compact JSON as strings, or long comments full of commas, can
be refused unparsed though the nodes it holds are within the bound, a block scalar (`|`) no less than a quoted one. A
file that passes is held to the bound exactly once parsed.

## Capture: what the BMC sends

### Messages

Package `wire` reads each HTTP message under its own bounds:

- One header line: 64 KiB (`wire.maxLine`).
- A whole head: 1 MiB (`wire.maxHead`).
- Headers in one message: 256 (`wire.maxHeaders`).
- Interim (1xx) answers before the final one: 8 (`wire.maxInterim`).

Past any of these, the answer is malformed. Its line records the rule it broke, never the bytes, and the run goes on.

### Time

Every request has a deadline, and so does the run. All but `--max-runtime` are set in the `--config` file, or are
fixed (see `tyto capture --help`).

- One request: `timeout`, 60 s by default.
- One probe: `probe-timeout`, 270 s, fixed.
- The run: `--max-runtime`, 2 h. Past it, the stop is `max-runtime`, exit 10.
- Health: `health-fails`, 3 failed checks in a row, gives stop `unhealthy`. `max-unhealthy`, 10 min unhealthy in all,
  gives stop `unhealthy-time`. Both fixed; both exit 10.

### Bodies

- One body: `max-body`, 64 MiB by default and at most 1 GiB (`capdir.MaxBody`). A body that comes coded is held to
  the same bound once decoded, and a body file to it as written, its redactions included, since a redaction can be
  longer than what it replaces. Past it, the first `max-body` bytes are kept and the line's `error` reads
  `body over N bytes`, unless the body's reading ended in another error, which the line reads instead. The bound
  holds the body as first written, before a secret met whole later in it is redacted where it came earlier, so a
  body whose final form would fit can still be cut and read `body over N bytes`. A body cut so and read again ends
  short of the cap by what its last bytes leave undecided. A body cut as it is read closes the connection. The run
  goes on, but past a service root, which the crawl is planned from: the stop is `policy`, exit 4, and a resume of the
  capture stops so too. Such a resume stops before it logs in and its journal is removed, so the session of an
  earlier run killed after the root's line is never deleted: it stays on the BMC until the BMC ends it. A session
  collection, a Systems collection or a system past the bound is read as one that did not answer 200.
- Bodies in all: 2 GiB (`capdir.MaxBodies`), the earlier runs' included when resumed. Past it, the stop is
  `write-error`, exit 10.

### Links

- One link: 2 KiB (`redfish.MaxLink`). A longer link is skipped with rule `outside`.
- Where a link sits: a JSON pointer of at most 1 KiB (`redfish.maxPointer`), at most 64 levels deep
  (`redfish.maxDepth`). A body past either gives no links, and the run goes on.
- Links held: `max-links`, 500000 (`redfish.DefaultMaxLinks`).
- Bytes of link text (pointers, raw forms and keys): `max-link-bytes`, 256 MiB (`redfish.DefaultMaxLinkBytes`).
  Past either bound, the stop is `max-links`, exit 10. The links held so far are written. Zero for `max-links`, `max-link-bytes`
  or `max-body` is refused: a run that holds nothing cannot finish.

### Collections and requests

- Members followed per collection, apart from log entry collections, Registries and JsonSchemas: `max-members`, 2000
  (`redfish.DefaultMaxMembers`).
- Log entry collections: `log-pages`, 2 pages after the first; `log-entries`, 20 entry resources.

  Past these, the crawl reads no further members and lists the collection under `caps` in `capture.json`.
- Systems the host phase reads: 256 (`capture.maxSystems`). Past it, no more are read.
- Changes the second pass keeps per resource: `pass2-changes`, 10000 (`redfish.DefaultPass2Changes`). Past it, the
  entry is marked `capped`.
- Requests: `--max-requests`, 50000. Past it, the stop is `max-requests`, exit 10.
- A session token: 16 bytes to 4 KiB (`capture.minToken`, `capture.maxToken`). Outside that range, the stop is
  `policy`, exit 4.

### What the run writes

- One line of `requests.jsonl`: 1 MiB (`capdir.MaxLine`). Past it, the stop is `write-error`, exit 10.
- `requests.jsonl` in all: 256 MiB (`capdir.MaxLines`). Past it, the stop is `max-log`, exit 10.
- The journal: 64 KiB (`capdir.MaxJournal`).
  - It holds at most 4 undeleted sessions (`capdir.MaxSessions`), counting the rest in `sessionsDropped`.
  - It holds digests of at most 8 tokens (`capdir.MaxSecrets`), counting the rest in `secretsDropped`.
- Runs of one capture: 101 (`capture.maxRuns`), the first and 100 resumes. Another resume exits 2.

The layout is in [the capture format](reference/capture-format.md).

## Reading a capture directory

The capture directory is the BMC's output at one remove: every reader holds it to bounds no lower than a run
writes. `capture.json` is itself read from the directory, so every bound taken from it has a ceiling of its own.

### Sanitize and verify

`tyto capture sanitize` and `tyto capture verify` read a capture under `capdir.CaptureBounds`:

- Files and bodies in all: `--max-input`, 4 GiB (`capdir.DefaultTotal`). It may be raised, never lowered.
- One body: `--max-body`, 64 MiB (`capdir.DefaultBody`), raised up to 1 GiB (`capdir.MaxBody`). The bound is the
  lower of this and the `maxBody` the capture records.
- `capture.json` and `probes.jsonl`: 1 MiB each (`capdir.MaxLine`).
- Lines of `requests.jsonl`: the capture's `maxRequests` plus the session DELETEs its runs can add, never more than
  1048576 (`capdir.maxCaptureLines`).
- Headers:
  - per list of one line, 4096 (`capdir.maxLineHeaders`);
  - one header's name and value, 256 KiB (`capdir.maxHeader`);
  - request headers of every line, and response headers of every line, 2097152 each (`capdir.maxListHeaders`).
- What the lines hold once decoded: a sixteenth of the total (`capdir.heldShare`).
- `links.jsonl`: 1 GiB (`capdir.MaxLinkFile`) and 2097152 lines (`capdir.maxCaptureLinks`).
- `volatile.json`: 16 MiB (`capdir.maxVolatile`), its entries decoded to at most 8 times its size
  (`capdir.volatileRatio`).

Past any of these, the run exits 2: "the input passes a limit".

The sanitizer then bounds its own work:

- Identifiers collected: 1048576 values (`sanitize.maxValues`) and 16 MiB of them (`sanitize.maxValueBytes`).
- Distinct member names: 1048576 (`sanitize.maxMembers`).

  Past either, exit 2: "the input holds too many identifiers".
- Coded bodies: each decoded to at most 64 MiB (`sanitize.maxDecoded`), 1 GiB in all per run (`sanitize.maxInput`).
  A body past either stays coded, unswept, and the report gives an `encoded` notice for it.
- Residual findings: 1048576 (`sanitize.maxFindings`). Past it, exit 2: "the input holds too many residual findings".
- A denylist or a waiver file: 1 MiB (`sanitize.MaxList`). Past it, exit 2: the file "cannot be read".
- An identity map read with `--map-in`: 64 MiB (`sanitize.maxMap`).
- An IPMI dump file: 16 MiB (`sanitize.maxIPMIFile`).
- A metrics file: 64 MiB (`sanitize.maxMetrics`). Past it, exit 2: "the metrics file passes a limit".

### Serve

`tyto serve` imports a capture under `importer.DefaultLimits`:

- Every file it reads, together: 4 GiB.
- Request lines: 1048576.
- One body: 1 GiB (`capdir.MaxBody`).
- Headers: 1024 per answer, 64 KiB per header, 1048576 over all answers.
- Entries a walk of the directory visits: 2097152, at most 64 directories deep (`importer.maxDepth`).
- What the answers hold once imported: 1 GiB.

Past any of these, serve exits 4, the capture refused. A sanitized capture a set names is read within the same bounds,
and within the bytes the roost has left for its captures where it has a budget.

`tyto roost check` reads the sanitized captures the roost's sets name one at a time, all of them within 8 GiB, twice
the bound on one: a capture at that bound leaves as much for the rest. Past it, the check exits 4, the set that names the
capture refused. Importing a capture takes about 4.5 times its bytes of memory, and the check frees each capture
before it reads the next, so its peak is one capture's, not the roost's.

## Platform trees

`tyto roost check`, and a node started on a tree, read each platform tree under these bounds (`platform` package):

- Entries the tree holds: 4096 (`platform.maxEntries`), its directories included. A name that starts with `.` is
  skipped, and does not count.
- Files read: 1024 (`platform.maxFiles`), each at most 384 KiB (`platform.maxFile`), 64 MiB in all (`platform.maxTotal`).

Past any of these, the tree is refused and `tyto roost check` exits 4, naming the entry or file.

## Machines

`tyto roost check`, and a node started on a machine, read a roost's machine files under these bounds (`roost` package).
A machine that holds a whole service's resource tree is large: thousands of resources and several MiB. The bounds leave
it room to grow several times over.

- One machine file: 32 MiB (`roost.maxMachineFile`); 2 Mi YAML nodes (`roost.maxMachineNodes`), a node for every 16
  bytes, so that the bytes bind first on a file of realistic bodies; 16384 entries in one mapping or sequence, its
  resources and failures included (`roost.maxMachineWidth`); 64 levels deep (`roost.maxMachineDepth`).
- Machine files: 256 (`roost.maxMachines`), 256 MiB in all (`roost.maxMachineTotal`), 16 Mi YAML nodes in all
  (`roost.maxMachineRoostNodes`).

A file whose structure could hold more nodes than the bounds leave it is refused before it is parsed, at the cost of a
pass over its bytes ([the model](#the-model)). The machines are read one at a time. On synthetic machines of realistic
bodies, reading one takes up to about 25 times its bytes of memory at its peak, up to some 400 bytes a node, so up to
about 750 MiB for a file at the bounds; once read, a machine holds about 9 times its bytes, some 160 bytes a node.
Machines read are kept for a reading again within 32 MiB of memory (`roost.machinesRead`), so one written from a file
of more than about 3 MiB is read again each time it is needed; readings of one file at once share one parse. A scenario
run reads each machine once as it opens the roost, and lets it go; it reads it again when the first of its scenarios
starts, for them all, and lets it go when the last ends. Past any bound, the roost is refused and `tyto roost check`
exits 4, naming the file.

## Authoring aids and compare

`tyto roost scaffold` and `tyto roost gaps` read a capture under the capture directory's bounds
([above](#reading-a-capture-directory)), and bound what they read of the roost and what they write and list (`author`
package):

- A directory they read, such as `captures/sanitized`: 4096 entries (`author.maxEntries`). Gaps over every capture: 64
  captures (`author.maxCaptures`). Past either, the command exits 4.
- Scaffold: 128 files (`author.maxFiles`); a tree file at most 384 KiB (`author.maxFileBytes`), the platform reader's own
  bound, and 8 MiB in all (`author.maxTotalBytes`); a machine file within the machine bounds above. Past any of these
  it writes nothing and exits 4. It derives at most 1024 signals (`author.maxSignals`), leaving any further measures
  for you to bind.
- Gaps lists at most 4096 gaps of one capture (`author.maxGaps`) and counts the rest as `more`.

`tyto roost compare` captures the served node under the crawl caps the set's capture records, and reports at most 64
changes of one body (`compare.maxChanges`), the rest as the class `more`, and lists at most 200 differences of one set
(`compare.maxListed`), counting the rest.

## Rule files and the sanitizer directory

A rule file comes from the binary or from a roost's `sanitizer/` directory. The roost is trusted, so these bounds
keep a mistaken file from exhausting a run; they are not a defence against a crafted one.

### One rule file

- Bytes: 256 KiB (`rules.MaxFile`).
- YAML nodes: 16384 (`rules.maxNodes`); width 2048 (`rules.maxWidth`); depth 6 (`rules.maxDepth`).
- Its name: 1 to 64 bytes of `a-z`, `0-9`, `-` and `_` (`rules.ValidName`).
- A property name: 128 bytes (`rules.maxProperty`). A type name: 64 bytes (`rules.maxType`).
- A rule's `members`: 64 (`rules.maxMembers`). A `prefix`: 32 bytes (`rules.maxPrefix`).
- `placeholders`: 256 (`rules.maxPlaceholders`), each at most 64 bytes (`rules.maxPlaceholder`).
- `credentialHeaders`: 64 (`rules.maxHeaders`), each at most 64 bytes (`rules.maxHeader`).

### A run's set

- Files named: 16 (`rules.maxNamed`), beside base.
- Rules over all the files: 4096 (`rules.maxRules`), of which suffix rules: 512 (`rules.maxSuffixes`).

### The sanitizer directory

- Rule files: 64 (`roost.maxRuleFiles`). Dotfiles are skipped, and do not count.
- Any other entry is refused: a link, a subdirectory, or a file not named `<name>.yaml`.

Past any of these, `tyto capture sanitize`, `tyto capture verify` and `tyto record sanitize` exit 2, naming the rule
file where they can. `tyto roost check` exits 4:

```console
$ tyto roost check r                              # 65 rule files and a dotfile
tyto roost check: sanitizer holds more entries than allowed
$ tyto capture verify --in san2 --roost r
tyto capture verify: the roost's sanitizer directory is refused
$ tyto capture verify --in san2 --roost r --rules site,big   # big.yaml over 256 KiB
tyto capture verify: rule file big is refused
$ tyto roost check r
tyto roost check: sanitizer rules: file big is over the byte limit
```

With 64 rule files and the dotfile, `tyto roost check r` exits 0.

### The report reader

`tyto capture verify` reads the report beside its input for the rule files listed there:

- at most 1 GiB of it (`sanitize.maxReport`);
- at most 17 entries (`sanitize.maxRecorded`): base and the 16 files a run may name.

It decodes that one member and skips the rest token by token. A report past either bound, or not as a run writes it,
exits 2: "the report beside --in is not usable". It trusts tyto's own report within that bound. See
[the sanitize report](reference/sanitize-report.md#how-verify-reads-the-report).

## Record and traces

`tyto record` relays everything a client sends and a BMC answers. Its bounds limit what it stores, never what it
relays.

It sets no deadline on a connection, the client's handshake, its wait for a request, and the dial and handshake to the
BMC included: the client's own timeout bounds each, as a client that leaves ends them. A stop ends at once a connection
that waits for a request, and cuts one with a request in flight at its drain's end (300 s by default,
`record.DefaultDrain`). See [record](guides/record.md).

- One body stored: 64 MiB (`record.DefaultLimits`). Bodies stored in all: 4 GiB.
- A request body stored: 1 MiB (`record.MaxBodyStored`). A longer one is only counted.
- One trace line: 32 MiB (`trace.MaxLine`).
- Per line: 512 header fields per list (`trace.MaxFields`), 512 query parameters (`trace.MaxParams`), 64 multipart
  parts (`trace.MaxParts`), 8 interim answers (`trace.MaxInterim`).
- A whole trace, for the tools that hold one whole: 1048576 lines and 4 GiB (`trace.RunLimits`).
- A stamp's rule files: 64 (`trace.MaxRuleFiles`).

A trace reader refuses a trace past its limits.

## A stale surface

A surface that goes stale keeps one copy, until it catches up or ends: the views the machine already holds of the
controllers it answers for, which cost the state they hold and no more, and a sample of each metric report entry. A
request keeps nothing of it. The samples are at most 16384, each of at most 4 KiB of text (`node.maxSamples`,
`node.maxSampleText`); an entry past either shows the value its key held in the copy, with the stamp it was captured
with. Setting a stale surface stale again keeps its copy, so it never holds two. The rows that status lists for it are at
most 256 for each controller behind it (`belief.maxDiffers`), and `unlisted` counts the rest.

## Snapshots and restores

A snapshot comes from the node, and a restore takes one back through the operator API. Both are held to these bounds:

- A machine's snapshot: 64 MiB (`machine.MaxSnapshot`). Past it, the restore is refused as too large.
- State entries and scheduled transitions: 1048576 (`machine.maxEntries`), and no more than the machine's own size
  allows.
- One key or text: 4 KiB (`machine.maxText`).
- Quantities: 16384 (`machine.maxQuantities`).
- Settings per computer: 4096, 1 MiB of names and values (`machine.maxSettings`, `machine.maxSettingBytes`).
- Virtual media slots per computer: 16 (`machine.maxMedia`).
- The event history: 262144 events and 16 MiB (`machine.maxHistEvents`, `machine.maxHistBytes`).
- The controllers' durable state beside the machine's snapshot: 16 MiB (`operator.MaxDurable`), checked entry by entry.
- A controller's id: 8 KiB (`node.maxID`). The snapshot's format number: 32 bytes (`node.maxFormat`).

A restore is whole or changes nothing.

## The operator API

The operator is trusted: these bounds keep a mistake from exhausting the node.

- A request body, for an act, a pin or a clock advance: 4 KiB (`operator.maxActBytes`). Past it, 413.
- A restore body: 80 MiB (`machine.MaxSnapshot` and `node.maxDurable`, the machine's 64 MiB and the 16 MiB durable
  state). Past it, 413.
  One restore body is held at a time.
- Pins: 256 (`pins.maxPins`), and 64 KiB of values in all (`pins.maxPinBytes`). Past either, 409.
- One clock advance: 24 h (`operator.maxAdvance`).
- Connections at once: 64 (`node.maxAdmin`). The next waits to be accepted.
- Deadlines, set in `node.adminServer` as literals with no named constant:
  - 10 s to read a request's head;
  - 1 min to read the whole request, a restore's body included;
  - 30 s for an idle connection.

## Firmware updates

- An image, pushed or in a form: the set's `maxImage`, 256 MiB by default and at most 4 GiB. It is hashed as it streams and
  never held; one declared over it is refused unread, and the connection closes. A body of no declared length is answered
  411 unread.
- A form: at most 4 parts, a part's head 8 KiB, its parameters and an extension part 4 KiB, 16 targets of at most 256
  bytes, and 64 KiB of the form's own framing besides the image.
- Reading an image: the guard renews at each read, and the whole may take no longer than its length at 1 MiB/s plus the
  guard, counted from the first read. A level move abandons it.
- A SimpleUpdate: a body of at most 16 KiB, an address of at most 1 KiB, and the form's bounds above for its targets. Its
  fetch: at most 3 redirects, a response head of 32 KiB, the image under `maxImage` as a pushed one, and the whole within
  the set's `fetch.limit`, 30 minutes at most and 2 by default. A level move, a controller reset or its client going
  ends it.
- Tasks held: 16 per controller. Expectations: 64. Runs kept: the last 64 finished, and a count of the rest.
- Images in a tree: 64. A version: 256 bytes; versions in one image: 64.
