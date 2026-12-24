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
  `max-bodies`, exit 10, and the capture cannot be resumed.

### Links

- One link: 2 KiB (`redfish.MaxLink`). A longer link is skipped with rule `outside`.
- Where a link sits: a JSON pointer of at most 1 KiB (`redfish.maxPointer`), at most 64 levels deep
  (`redfish.maxDepth`). A body past either gives no links, and the run goes on.
- Links held: `max-links`, 500000 (`capture.DefaultMaxLinks`).
- Bytes of link text (pointers, raw forms and keys): `max-link-bytes`, 256 MiB (`capture.DefaultMaxLinkBytes`).
  Past either bound, the stop is `max-links`, exit 10. The links held so far are written. Zero for `max-links`, `max-link-bytes`
  or `max-body` is refused: a run that holds nothing cannot finish.

### Collections and requests

- Members followed per collection, apart from log entry collections, Registries and JsonSchemas: `max-members`, 2000
  (`capture.DefaultMaxMembers`).
- Log entry collections: `log-pages`, 2 pages after the first; `log-entries`, 20 entry resources.

  Past these, the crawl reads no further members and lists the collection under `caps` in `capture.json`.
- Systems the host phase reads: 256 (`capture.maxSystems`). Past it, no more are read.
- Changes the second pass keeps per resource: `pass2-changes`, 10000 (`capture.DefaultPass2Changes`). Past it, the
  entry is marked `capped`.
- Requests: `--max-requests`, 50000. Past it, the stop is `max-requests`, exit 10.
- A session token: 16 bytes to 4 KiB (`capture.minToken`, `capture.maxToken`). Outside that range, the stop is
  `policy`, exit 4.

### What the run writes

- One line of `requests.jsonl`: 1 MiB (`capdir.MaxLine`). Past it, the stop is `max-line`, exit 10, and the capture
  cannot be resumed.
- `requests.jsonl` in all: 256 MiB (`capdir.MaxLines`). Past it, the stop is `max-log`, exit 10.
- The journal: 64 KiB (`journal.MaxBytes`).
  - It holds at most 4 undeleted sessions (`journal.MaxSessions`), counting the rest in `sessionsDropped`.
  - It holds digests of at most 8 tokens (`journal.MaxSecrets`), counting the rest in `secretsDropped`.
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
- Kept places of one collected original glued inside longer text: 64 (`sanitize.maxKeptOf`), each its own finding;
  the 65th is one finding that counts the rest, and the places after it are not held.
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

A node that serves IPMI over LAN reads one datagram at a time, of at most 1024 bytes (`ipmi.MaxDatagram` of `view/ipmi`),
and drops a longer one. Those that come faster than it answers wait in the socket's buffer, and the kernel drops what does
not fit. At most 256 wait for an `ipmi-latency` fault (`node.maxDelayed`), and one more is dropped.

The protocol faults armed on a node are at most 64, over every surface (`fault.MaxFaults` of `view/fault`).

Each surface has a log of its requests, whose oldest entries give way, and the status counts those that did:

- Redfish: 4096 requests (`controller.maxLog`), and 4 MiB of their methods, paths, queries, kinds of authentication
  and faults (`controller.maxLogBytes`). Counted as `requestsDropped`.
- IPMI over LAN: 4096 requests (`controller.maxIPMILog`), which hold no data of theirs. Counted as `ipmiRequestsDropped`.

A flood over one surface takes nothing from the log of the other.

## Platform trees

`tyto roost check`, and a node started on a tree, read each platform tree under these bounds (`platform` package):

- Entries the tree holds: 4096 (`platform.maxEntries`), its directories included. A name that starts with `.` is
  skipped, and does not count.
- Files read: 1024 (`platform.maxFiles`), each at most 32 MiB (`platform.maxFile`), 256 MiB in all (`platform.maxTotal`),
  the bounds of a machine file, since a controller that answers thousands of measures binds each in a row of its set and
  a signal of its hardware file.
- YAML nodes: 2 Mi in one file (`platform.maxFileNodes`), counted before the file is parsed, and 16 Mi in all
  (`platform.maxNodes`). Entries in one mapping or sequence: 32 Ki (`platform.maxWidth`), which holds a set to 32768
  stated rows, and a hardware file to 32768 signals; the sets a bundle selects bind at most 32768 together
  ([below](#binding-a-capture)).

- The texts of a set's `ipmi` `identify`: 64 bytes each.
- The sensor data records of a set's `ipmi` `sdr`: 1024 (`platform.MaxSDRs`), each at most 260 bytes with its header
  (`platform.maxSDR`). Stated by fields, so many take about 1.5 MB and 100 thousand nodes of the set's file, well within its
  bounds. The readings of 1024 signals that move at each second cost about 0.15 ms a second of the node's clock, as
  much as the signals themselves do, so that an advance of 24 h takes about 26 s and not 13 s. A linearization whose
  readings do not rise or fall throughout costs more, as each of its 256 readings is looked at.
- The FRU inventory devices of a set's `ipmi` `fru`: 255, by their ids. One has at most 65535 bytes, and where
  it is stated by its areas 2040 in each of them and 255 in each of its records, with no area starting past byte 2040. These
  are the bounds of IPMI itself. Each read of a device whose texts are places reads each of their Redfish resources once: 22 texts
  in a body of 100 KB cost about 1.6 ms a read.
- The delay of an emulation file's line, for each edge: 1 second (`platform.maxLineDelay`), within which a firmware's
  watchdog for its power good waits for the board.
- The drives of an emulation file's recipe: a flash at most 4 GiB (`platform.maxFlash`), an eMMC at most 64 GiB
  (`platform.maxEMMC`), a piece's `from` and the default environment's `at` within an image of 64 GiB, and the flashes
  at most 16 GiB in all (`platform.MaxWritten`). When the drives are built, not when the tree is read, the build is held
  to the same 16 GiB, each flash in full and of an eMMC's pieces each block of 64 KiB that is not all zeros, at its
  length, with drives already there not counted; past it the build is refused (`emulated.ErrWriteBound`) and leaves none.

A family's pattern, as the `version` of its `ipmi`, is at most 1 KiB (`profile.maxPattern`). Its OEM commands are at most 128
rows (`profile.maxOEMRows`), each of which may tell of 255 bytes of a request (`profile.maxOEMData`) and answer 247
(`profile.maxOEMAnswer`), as many as fit every framing.

Past any of these, the tree is refused and `tyto roost check` exits 4, naming the entry or file.

## Binding a capture

A node started on a tree, and `tyto roost check` for each start it models, binds the capture's places under these
bounds (`ingest/generate` package):

- Stated rows: 32768 (`generate.maxRows`), those of every set the bundle selects together, and the boot progress rows a
  system's power row derives, two at most for each.
- A row's place or source: 1 KiB (`generate.maxRowText`); holes in a row: 8 (`generate.maxHoles`).
- Places the rows bind: 65536 (`generate.maxPlaces`). Paths and pointers tried against the rows: 16 Mi
  (`generate.maxTries`). A row whose path and pointer hold no hole is tried at that path and pointer alone, so it costs
  a try and a pointer; one with a hole is tried at every path, and at every pointer of each path it matches.

Past any of these, the start is refused, and `tyto roost check` exits 4, naming the bundle and the capture, and the row
of the set where one is refused alone, or else which of the rows, tries and places the rows pass together.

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
- Scaffold: 128 files (`author.maxFiles`); a tree file at most 32 MiB (`author.maxFileBytes`) and 256 MiB in all
  (`author.maxTotalBytes`), the platform reader's own bounds; a machine file within the machine bounds above. Past any
  of these it writes nothing and exits 4. It derives at most 1024 signals (`author.maxSignals`), leaving any further
  measures for you to bind.
- A firmware image's version text, as an image, a firmware or a relay names it: 255 bytes (`author.imageBytes`, the
  family's own bound on an image's name). A longer one is not read, as if no member gave a name.
- A content type proposed as a form: its type, its subtype and its charset at most 64 characters each. A longer one
  is left for you to write.
- A key in a file they write: 1024 characters before its colon, YAML's bound on an implicit key. A longer one is
  written as an explicit key (`? key` then `: value`), which YAML does not bound (`author.maxImplicit`).
- Gaps lists at most 4096 gaps of one capture (`author.maxGaps`) and counts the rest as `more`.
- Gaps `--propose` never proposes what would take a file past the bytes or nodes its loader reads it within (a tree
  file's above, a family file's 384 KiB and 64 Ki nodes), a tree past its 256 MiB and 16 Mi nodes, or the roost's
  trees past the 256 MiB a check reads. It sizes a fragment as written at two spaces to a level, as tyto writes its
  files, the keys on the way to it included, and counts what every capture of the run proposes. What would not fit is
  counted in one judged fragment of that file and class, and a signal is proposed only with its row. Nor does it propose
  a measure's row past the 32768 stated rows a bundle may hold (`generate.maxRows`), counting the rows of every set the
  bundle selects, two more for each row of a system's power, which may derive its boot progress, and what the run
  proposes, nor past the tries and places the bundle's rows of a pattern leave its rows of one place each; what would
  pass them is counted in one judged fragment of the set. Nor does it propose a signal past the 32768 entries of a
  hardware file's `signals`, or the key work of its tree past what the loader reads. What it reads of the captures the
  set's bundles start, to tell whether each shows a row's place, is at most 64 MiB a run (`author.maxServed`), the
  captures read within twice an import's bytes; past it, the measure is judged.

`tyto roost compare` captures the served node under the crawl caps the set's capture records, and reports at most 64
changes of one body (`compare.maxChanges`), the rest as the class `more`, and lists at most 200 differences of one set
(`compare.maxListed`), counting the rest.

## The roost's digest

`tyto roost check`, `tyto serve --roost` and the scenario runner name a roost by the content digest of its tracked
content (`roost` package). The walk is bounded above what `roost check` admits, so only a roost the check refuses can
pass a bound:

- Entries, files, directories and links together: 2 Mi (`roost.maxDigestEntries`).
- The elements of one name below the roost: 40 (`roost.maxDigestDepth`).
- Bytes read, of files and of the names links hold: 5 GiB (`roost.maxDigestBytes`), hashed as they stream.

A special file is refused unread. Past any bound the roost is refused in fixed words, and no partial digest is shown.

## A capture's digest

`tyto serve` and the scenario runner name each sanitized capture of a roost they serve by the digest of its content
(`roost` package), taken once in a node's life, when the node first serves it. Its bounds are those an import of the capture reads within:

- Entries, files and directories together: 2 Mi (`roost.maxCaptureEntries`).
- Bytes read: 4 GiB (`roost.maxCaptureBytes`), hashed as they stream.
- Depth: none of its own; the import, which a node makes of the capture first, holds it to its own.

A link or a special file in the capture is refused unread. Past any bound, or at such an entry, the start is refused at
the set file that names the capture, in fixed words.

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
- Body bytes the disk has not yet taken: 8 MiB a body (`trace.maxPending`) and 128 MiB in all (`trace.maxPendingTotal`), as
  a slow disk holds no client up. Past either, the rest of that body is counted and not stored, and the run exits 10.
- One trace line: 32 MiB (`trace.MaxLine`).
- Per line: 512 header fields per list (`trace.MaxFields`), 512 query parameters (`trace.MaxParams`), 64 multipart
  parts (`trace.MaxParts`), 8 interim answers (`trace.MaxInterim`).
- A whole trace, for the tools that hold one whole: 1048576 lines and 4 GiB (`trace.RunLimits`).
- A stamp's rule files: 64 (`trace.MaxRuleFiles`).
- Client connections at once: 128 (`record.maxConns`). One past it is closed before its TLS handshake and counted lost
  in a gap record, the run says so once in its log, and it exits 10.

A run's trace is held to `trace.RunLimits`. A line's room in it is held once its place is taken, so the bodies of the
answers after it cannot spend it. Once the trace is at its limits the run says so once in its log, and the lines after
are lost: their bodies are removed, a gap record at the trace's end counts them, and the run exits 10. The relay goes on
relaying. A trace reader refuses a trace past its limits.

## A stale surface

A surface that goes stale keeps one copy, until it catches up or ends: the views the machine already holds of the
controllers it answers for, which cost the state they hold and no more, a sample of each metric report entry, and what
each controller shows of its own, which is no more than the controller itself may hold of it: its settings, the entries
its logs appended, its Tasks, its subscriptions and the boot store it holds aside. A request keeps nothing of it. The
samples are at most 16384, each of at most 4 KiB of text (`node.maxSamples`, `node.maxSampleText`); an entry past either
shows the value its key held in the copy, with the stamp it was captured with. Setting a stale surface stale again keeps
its copy, so it never holds two. The rows that status lists for it are at most 256 for each controller behind it
(`belief.maxDiffers`), and `unlisted` counts the rest. One of IPMI keeps the users, of whom there are 16 at most, the
channel's access, the firmware revision, the state of the chassis, the boot options, the readings of the sensors, the 16
parameters of the LAN configuration that are not its family's, of at most 18 bytes each, and the entries that the event log
appended.

## Snapshots and restores

A snapshot comes from the node, and a restore takes one back through the operator API. Both are held to these bounds:

- A machine's snapshot: 64 MiB (`machine.MaxSnapshot`). Past it, the restore is refused as too large.
- State entries and scheduled transitions: 1048576 (`machine.maxEntries`), and no more than the machine's own size
  allows.
- One key or text: 4 KiB (`machine.maxText`).
- Quantities: 16384 (`machine.maxQuantities`).
- Settings per computer: 4096, 1 MiB of names and values (`machine.maxSettings`, `machine.maxSettingBytes`).
- Virtual media slots per computer: 16 (`machine.maxMedia`).
- Network cables pulled out, per computer: 64 (`machine.maxCables`).
- The event history: 262144 events and 16 MiB (`machine.maxHistEvents`, `machine.maxHistBytes`).
- The sensors of IPMI past a threshold, of each controller: as many as a set may have records (`platform.MaxSDRs`).
- The controllers' durable state beside the machine's snapshot: 16 MiB (`operator.MaxDurable`), checked entry by entry.
- A controller's id: 8 KiB (`node.maxID`). The snapshot's format number: 32 bytes (`node.maxFormat`).

A restore is whole or changes nothing.

## Consoles

- What a computer's host wrote to its serial console: the last 64 KiB (`machine.maxOutput`). The oldest bytes go first, and
  a reader is told how many it missed.
- What was typed to a host and not yet read: 4 KiB (`machine.maxTyped`). What would go past it is refused whole until the host
  reads, and whoever types is told so.
- Serial over LAN has at most 251 characters of the output under way to its one console, in a packet that goes again at most 7
  times. One that the console acknowledges in part goes again whole, at once and with all its retries anew, so a console that
  never takes the whole has the same packet again for as long as it answers so. The rest waits in the 64 KiB above, which a slow
  console does not hold up. What the bound took before it was sent, and what no retry got through, is counted as
  `solCharactersLost`. It takes no goroutine and no timer of its own.

## Probing an image

`tyto fw probe` holds what the emulator and the firmware make to these bounds:

- The emulator's list of its trace events: 1 MiB (`emulated.maxEvents`), within 30 seconds (`probe.traceWait`). Without the
  event for unanswered I2C starts in it, the report says that there is no list of addresses.
- The trace of those starts: 16 MiB (`probe.traceBytes`) and 262144 lines (`probe.traceLines`) are read, and the report says
  when there was more. 64 distinct addresses are kept (`probe.maxItems`). The emulator writes the trace in the run's own
  directory, which is removed with the run. The probe looks at the trace's size every 100 ms (`probe.pinsEvery`), and
  once it is past 16 MiB turns the event off over the monitor, so that the file stops growing; a monitor that refuses
  stops the run.
- The console: a line is read up to 1 KiB (`probe.maxLine`), and the bytes of a line past that are passed over unread.
- The pins: every 100 ms (`probe.pinsEvery`), each read under the monitor's 10 s timeout.

## A host's virtual machine

Where `serve --vm` runs a computer's host, the program's monitor and console are held to these bounds:

- A line of the monitor: 1 MiB (`qmp.maxLine`). An event's data: 4 KiB (`qmp.maxData`). Events waiting to be handled:
  1024 (`qmp.maxEvents`). Past any of them the stream breaks and the host is lost, as it is when a command or the
  greeting takes more than 10 seconds (`qmp.timeout`).
- Words of the guest waiting to be told to the machine: 64 (`vm.maxTold`). Past it a guest's resets are dropped, and the
  oldest word of a firmware's boot gives way to a newer one.
- Console text held for the machine: the last 64 KiB (`vm.maxText`), told at most 4 KiB at once (`vm.maxWrote`), and 1 MiB
  taken ahead of an event (`vm.maxSettle`). Text typed that the guest has not read: 4 KiB (`vm.maxTyped`). A line the
  console is watched for: 2 KiB (`vm.maxLine`); a longer one is dropped whole.
- What the program writes to its standard error: the first 8 KiB of each run (`vm.maxStderr`).
- The firmware's variables: a store of 4 MiB (`efivars.maxImage`), 2048 variables (`efivars.maxVars`), names of 1 KiB
  (`efivars.maxName`), and 32 nodes a boot option's path (`efivars.maxNodes`).

## A host's virtual media

Where `serve --vm` runs a computer's host, an image that a client inserts is fetched by the node and held to these bounds:

- An image: 16 GiB (`vm.defaultLimits`). One declared or sent past it is not given, and is said to be too large.
- A fetch: no byte for 30 seconds, or 30 minutes in all, of the node's clock, and it has stalled (`vm.defaultLimits`).
- Redirects: 3, each to `http` or `https` (`fetch.maxRedirects`), and a response head of 32 KiB (`fetch.maxHead`).
- Images held at once: 4 (`vm.MaxMedia`). A slot past them waits for a port to free.
- A boot that asks for an image on its way waits a minute of the node's clock for it (`vm.defaultLimits`).
- An eject waits 5 seconds for the guest to let the device go (`vm.defaultLimits`).

## Scenario runs

A scenario is trusted roost data: these bounds keep a broken service or a mistake in a scenario from holding a run.

- Requests of one run, over Redfish and IPMI, each element of an `each` and each poll counted: 4096
  (`scenario.maxRunRequests`).
- Elements of one `each`: 256 (`scenario.maxEach`).
- A saved value: 64 KiB (`scenario.maxSaved`); all saved values: 1 MiB (`scenario.maxSavedAll`).
- A path, as written and after substitution: 2 KiB (`roost.maxPathText`); a login, an argument or a bundle: 256 bytes
  (`scenario.maxText`).
- A body or operand as encoded: 64 KiB (`roost.maxEncoded`). Past it, the check fails as "bound exceeded".
- The operator status read: 1 MiB (`scenario.maxStatus`).
- A run: 15 min of the wall clock (`scenario.maxRunTime`).
- A logout or an abandon at the end of a run: 1 s (`scenario.logoutTime`), after which it is given up.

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

## Accounts, settings and certificates

- An account policy a client writes, a minimum or maximum password length or a lockout value: a whole number from 0 to
  1 Mi (`controller.maxPolicy`), the bound a captured value is used within. The session timeout a client writes: 30 to
  86400 seconds, as the DMTF schema bounds it. Past either, the family's refusal, which names the property and never
  the value.
- An attribute registry staged settings are judged by: 4096 attributes, each enumeration of at most 256 values
  (`capability.maxRegistered`, `capability.maxRegValues`). A registry past either is not read, each attribute is judged
  by its captured kind, and the run's validity says so.
- A replacement certificate: its chain and key at most 16 KiB of PEM (`controller.maxServed`), as given and as kept; an
  RSA key of 2048 to 8192 bits. Past either, the family's refusal, which quotes none of it.

## Event logs and the event service

- A log's entries: its model's `capacity`, at most 4096 (`platform.MaxLogCapacity`); logs per controller: 8
  (`platform.MaxLogs`). Past its capacity a log that wraps drops its oldest, and one that stops appends nothing. A
  restore reads no more entries than the controller's logs hold together. A record that a client of IPMI adds is one entry
  of them, and holds 16 bytes.
- Subscriptions: the set's `subscriptions`, at most 64. Past it, the family's limit refusal.
- A subscription's body: 4 KiB (`controller.maxSubscribe`), its destination 1 KiB (`controller.maxDestination`) and its
  context 256 bytes (`controller.maxContext`). Past any, the family's refusal, which never quotes the body.
- Events waiting for one destination: 16 (`controller.maxQueued`). Past it, that destination misses the event; no
  other waits on it.
- A push: the captured service's `DeliveryRetryAttempts` tries after the first, at most 10, started its
  `DeliveryRetryIntervalSeconds` apart, at most an hour; each waits the set's `timeout` of node time, at most 5 min, and
  at most 5 min of the wall where the node's clock stands still, for an answer, follows no redirect, and reads at most
  4 KiB of it (`controller.maxPushAnswer`). The node stopping ends it; a move to another level carries it, and what waits,
  to the controller at the new level.
- Streams at once: the set's `streams`, at most 16. Past it, 503. Events waiting for one stream's client: 16; a client
  that falls behind further is cut off. A controller reset, a restore, a move or the node stopping ends every stream.
- A controller that is down (booting, without AC, or crashed) logs and sends nothing: what the machine does meanwhile
  is lost to it, its pushes stop and drop what waits for them, and its streams end. One held across an act is down only
  where the act takes its power; otherwise it keeps its streams and pushes, and logs what happened meanwhile. A restore
  ends its subscriptions.
