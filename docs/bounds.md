# Bounds

This page lists the bounds that a simulated node, and the tools beside it, hold their inputs to, by count and by bytes: the
value, the constant or setting it comes from, and what happens past it. What reads a BMC, a capture directory, a trace or a
roost's files is roost's, and so are [its bounds][roost: bounds.md]: tyto reads those files with roost's packages.

## The model

A BMC can malfunction: a body that never ends, broken JSON, links without end, headers by the thousand, or silence on
an open connection. tyto treats it as broken, not as an attacker, and trusts the roost and the operator. The threat
model, and the rules that follow from it, are in [security](security.md#threat-model). The hard line is that no real
secret leaks from realistic BMC output.

Values are cited by the constant or setting that holds them, `package.Name`. A lower-case name is unexported and is
found in that package's sources. The packages `espi`, `gqlguard` and `qmp` are
[libhootl](https://github.com/sineferro/libhootl)'s. "Exit N" is the command's exit code.

## Importing a capture

`tyto serve` imports a capture under [the bounds of roost's importer][roost: bounds.md#importing-a-capture]: 4 GiB of files,
1048576 request lines, 1 GiB held once imported. Past any of them, serve exits 4, the capture refused. A sanitized capture a
set names is read within the same bounds, and within the bytes the roost has left for its captures where it has a budget.

`tyto roost check` reads the sanitized captures the roost's sets name one at a time, all of them within 8 GiB, twice
the bound on one: a capture at that bound leaves as much for the rest. Past it, the check exits 4, the set that names the
capture refused. Importing a capture takes about 4.5 times its bytes of memory, and the check frees each capture
before it reads the next, so its peak is one capture's, not the roost's.

`tyto roost device` and `tyto roost gpus` read a file of `--with` of at most 1 MiB, with 65536 YAML nodes and 32 levels. A file
past any of them is a usage error.

## What a served node takes and keeps

A node that serves IPMI over LAN reads one datagram at a time, of at most 1024 bytes (`ipmi.MaxDatagram` of `view/ipmi`),
and drops a longer one. Those that come faster than it answers wait in the socket's buffer, and the kernel drops what does
not fit. At most 256 wait for an `ipmi-latency` fault (`node.maxDelayed`, and `maxDelayed` of `node/board` for a node whose
BMC is emulated), and one more is dropped.

The protocol faults armed on a node are at most 64, over every surface (`fault.MaxFaults` of `view/fault`).

A process serves at most 64 nodes, and a deployment numbers its nodes from 1 to 64 (`serve.maxCount`): past either, serve
exits 2. The file of `--identity` is at most 1 MiB, with 65536 YAML nodes and 512 entries in one mapping
(`serve.identityLimits`).

Each surface has a log of its requests, whose oldest entries give way, and the status counts those that did:

- Redfish: 4096 requests (`controller.maxLog`), and 4 MiB of their methods, paths, queries, kinds of authentication
  and faults (`controller.maxLogBytes`). Counted as `requestsDropped`.
- IPMI over LAN: 4096 requests (`controller.maxIPMILog`), which hold no data of theirs. Counted as `ipmiRequestsDropped`.

A flood over one surface takes nothing from the log of the other.

The machine of a node keeps the last 256 changes of its computers' clocks (`machine.maxClockSets`), to stamp what is told late by
the clock as it was. What is of before them is stamped by the clock as the oldest of them found it.

A machine comes to the state it starts in through at most 4096 instants at which a transition falls due
(`machine.maxSettleSteps`). One that has not settled by then is refused.

## Binding a capture

A node started on a tree, and `tyto roost check` for each start it models, binds the capture's places under [the bounds of
roost's binding][roost: bounds.md#binding-a-capture], such as 32768 stated rows. Past any of these, the start is refused, and
`tyto roost check` exits 4, naming the bundle and the capture, and the row of the set where one is refused alone, or else
which of the rows, tries and places the rows pass together.

## Compare

`tyto roost scaffold` and `tyto roost gaps` are roost's, within [roost's bounds][roost: bounds.md#authoring-aids].

`tyto roost compare` captures the served node under the crawl caps the set's capture records, and reports at most 64
changes of one body (`compare.maxChanges`), the rest as the class `more`, and lists at most 200 differences of one set
(`compare.maxListed`), counting the rest.

## A stale surface

A surface that goes stale keeps one copy, until it catches up or ends: the views the machine already holds of the
controllers it answers for, which cost the state they hold and no more, a sample of each metric report entry, and what
each controller shows of its own, which is no more than the controller itself may hold of it: its settings, the entries
its logs appended, its Tasks, its subscriptions and what it holds for IPMI: the users, of whom there are 16 at most, the
channel's access, the marks of the chassis, the boot options and the LAN configuration, and the readings of the sensors. A request keeps nothing of it. The
samples are at most 16384, each of at most 4 KiB of text (`node.maxSamples`, `node.maxSampleText`); an entry past either
shows the value its key held in the copy, with the stamp it was captured with. Setting a stale surface stale again keeps
its copy, so it never holds two. The rows that status lists for it are at most 256 for each controller behind it
(`belief.maxDiffers`), and `unlisted` counts the rest. IPMI and Redfish go stale apart, each with a copy of its own.

## Snapshots and restores

A snapshot comes from the node, and a restore takes one back through the operator API. Both are held to these bounds:

- A machine's snapshot: 64 MiB (`machine.MaxSnapshot`). Past it, the restore is refused as too large.
- State entries and scheduled transitions: 1048576 (`machine.maxEntries`), and no more than the machine's own size
  allows.
- One key or text: 4 KiB (`machine.maxText`).
- Quantities: 16384 (`machine.maxQuantities`). A `machine-identity` or a `machine-replace` after which there would be
  more is a 409, `too-many-numbers`. The numbers of the start that a snapshot has count as state entries.
- Settings per computer: 4096, 1 MiB of names and values (`machine.maxSettings`, `machine.maxSettingBytes`).
- Virtual media slots per computer: 16 (`machine.maxMedia`).
- Network cables pulled out, per computer: 64 (`machine.maxCables`).
- Network ports whose link is down, per computer: 64 (`machine.maxLinksDown`).
- The event history: 4096 instants, 262144 events and 16 MiB (`blueprint.maxHistory`, `machine.maxHistEvents`,
  `machine.maxHistBytes`). Past any, the oldest go. The logs of the controllers have taken each before it goes, so an advance of the
  clock loses no entry of them, however far it goes.
- The sensors of IPMI past a threshold, of each controller: as many as a set may have records (`platform.MaxSDRs`).
- The physics of a machine's snapshot: a temperature for each part and supply, one for each die where any part has one, a speed
  from 0 to 1 for each fan or pump on a curve, and a text for each signal told, all by name and none more or fewer; each counts as
  a state entry, and a temperature is at most 1e12 C from 0.
- The controllers' durable state beside the machine's snapshot: 16 MiB (`node.maxDurable`), checked entry by entry.
- A controller's id: 8 KiB (`node.maxID`). The snapshot's format number: 32 bytes (`node.maxFormat`).

The act `snapshot-take` has a node keep one snapshot, the last taken, until it stops: a fetch does not drop it, and the next takes
its place once it is made, so two are held for that moment, and one being sent is held until it is. Its size is the machine's own,
uncompressed and with no cap of its own: the operator is trusted, and what the machine and the controllers hold is bounded above.
A machine of 2000 signals is some 0.1 MB and one of 15000 some 0.8 MB, so a process of 500 nodes of the first kind holds 50 MB,
and one of 500 whose snapshots are 4 MB each holds 2 GB, until each takes its next.
Its name is 1 to 64 characters.

A restore is whole or changes nothing.

Of a controller that no life of the node serves at the bundle, a snapshot has at most 65536 stored values, as many report entries
and 32768 entries of logs (`node.asideBounds`). Of one that is served, it has no more than its rules allow.

## Consoles

- The host's POST codes that wait for an emulated BMC's firmware: 256 (`emulated.maxPosts`), and each for 5 seconds
  (`emulated.postWait`). Past either a code is dropped, the oldest first, and counted in the log once a boot.
- What a computer's host wrote to its serial console: the last 64 KiB (`machine.maxOutput`). The oldest bytes go first, and
  a reader is told how many it missed.
- What was typed to a host and not yet read: 4 KiB (`machine.maxTyped`). What would go past it is refused whole until the host
  reads, and whoever types is told so.
- Serial over LAN has at most 251 characters of the output under way to its one console, in a packet that goes again at most 7
  times. One that the console acknowledges in part goes again whole, at once and with all its retries anew, so a console that
  never takes the whole has the same packet again for as long as it answers so. The rest waits in the 64 KiB above, which a slow
  console does not hold up. What the bound took before it was sent, and what no retry got through, is counted as
  `solCharactersLost`. It takes no goroutine and no timer of its own.

## The orders to an emulated controller

What an operator asks of an emulated controller while its emulator starts or stops waits for that, one order of a kind: a start,
a stop, a reset, a reset to factory, a new controller. A later one takes the place of those that it makes moot, so ten resets
that wait are one. Each call has its answer at once, and what is left does what the last ones asked.

## The eSPI bus of an emulated BMC

- A message of the emulator's: 4 KiB and 11 bytes (`espi.maxPayload`), and each kind has its own least and most. One past them,
  or out of its place, ends the connection, which is made again after 100 ms.
- Answers that wait for the firmware to take the one before: 8 (`espi.maxAnswers`). A request past them gets none.
- The firmware's acknowledgement of a warning, or the emulator's word that it met a wire: a second each (`espi.stepBound`). The
  wires go on without it.
- A reset lasts 10 ms at least (`espi.resetHold`).
- A request of the host's over KCS or SSIF waits for the wires of its boot: 3 seconds in all (`board.bootWait`), of which 2 for
  the emulator to meet them (`espi.settleBound`). So does a POST code: a second for the machine's part (`board.codeWait`) and the
  same 2. Where the 2 ran out, nothing waits for them again until a wire changes or the emulator is connected to anew.
- These waits go by the node's clock, while the emulator runs in real time. With an emulated BMC the operator can neither scale nor
  advance that clock, so it runs at the real rate too.
- The firmware's requests for the chipset's flash: one at a time, of at most 4 KiB read or written, or a block of 256 KiB erased.
  The flash is at most 4 GiB, and counts in what one build writes.
- The emulator's word on whether it has the device: 10 seconds and 1 MiB (`emulated.espiListed`, `emulated.maxList`).

## Probing an image

`tyto fw probe` holds what the emulator and the firmware make to these bounds:

- The emulator's list of its trace events: 1 MiB (`emulated.maxList`), within 30 seconds (`probe.traceWait`). Without the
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

- A line of the monitor: 2 MiB (`qmp.maxLine`). An event's data: 4 KiB (`qmp.maxData`). Events waiting to be handled:
  1024 (`qmp.maxQueue`). Past any of them the stream breaks and the host is lost, as it is when a command
  takes more than 10 seconds or the greeting more than a minute (the defaults of `qmp.Options`). A computer that loses its power
  meanwhile ends the wait for the greeting, and the program, at once.
- Words of the guest waiting to be told to the machine: 64 (`vm.maxTold`). Past it a guest's resets are dropped, and the
  oldest word of a firmware's boot gives way to a newer one.
- Orders of the machine that wait for what runs the host, the program of `--host-program` too: 1024 (`machine.maxOrders`). Past
  it a press, an NMI or typed text is dropped, a pause or a resume takes the place of those before it, and a kill or a reset that
  of the orders it makes moot. Any other order still waits.
- Console text held for the machine: the last 64 KiB (`vm.maxText`), told at most 4 KiB at once (`vm.maxWrote`), and 1 MiB
  taken ahead of an event (`vm.maxSettle`). Text typed that the guest has not read: 4 KiB (`vm.maxTyped`). A line the
  console is watched for: 2 KiB (`vm.maxLine`); a longer one is dropped whole.
- What the program writes to its standard error: the first 8 KiB of each run (`vm.maxStderr`).
- The program of a VM that was killed, to let go of the disks as the next one opens: 2 seconds, tried again every 50 ms
  (`vm.heldWait`, `vm.heldPause`).
- PCIe slots: 8 (`vm.MaxSlots`). With any, the guest's memory, as large as ever, is shared memory. The program waits 5 seconds of
  its own for a device in a slot that does not answer: at its start, after which it ends, and at each access of the guest. A
  reset that waits so for longer than the monitor's 10 seconds loses the host.
- The call at a slot's control socket: 5 seconds of the node's clock for an answer, and for all slots together as the host starts;
  half a second before a device that is in use is told again (`vm.defaultLimits`); a head of 8 KiB (`vm.maxSaidHead`), and 1 KiB of
  the body (`vm.maxSaid`).
- Another program's orders for the computer: an answer of 16 KiB (`vm.maxAnswer`) and a head of 8 KiB, which has 10 seconds of the
  node's clock (`vm.defaultLimits`) beside the 30 that the program may hold it for (`vm.ordersWait`), and a second between two
  questions (`vm.defaultLimits`). As the AC goes the program has 5 seconds for what it is told. As it comes back it has 5 for what
  it is asked, and 5 more to be told if it holds the computer (`vm.defaultLimits`). The next start waits for that. The arguments
  of a boot: 4 KiB (`vm.maxArguments`). Its kernel: 3 GiB (`vm.maxKernel`), and its initramfs: 3 GiB and 1 MiB
  (`vm.maxInitramfs`), each streamed to a file of the VM's directory, with the bounds in time of [an
  image](#a-hosts-virtual-media).
- Functions of the devices in PCIe slots: 128 (`vm.MaxFunctions`), the physical ones and those of plain slots counted, over all
  slots of all nodes of a run. Past it serve exits 2 where any is virtual, and warns on the log where none is. It bounds the open
  files that QEMU has on the way to their programs, two at a time for each function whose program reads them, which Linux counts
  for the user. Of the program's warnings that a virtual function's place is not valid the first 8 are kept (`vm.maxWarnings`),
  and of the virtual functions with no program the first 3 are named (`vm.maxNamed`).
- A PCI layout that a guest is shown: 32 root buses beside bus 00 (`vm.maxRoots`), and the 256 buses of one domain, of which each
  root, port and slot takes one. Roots that do not have their own number are given one past the buses of all eight slots.
- Virtio serial ports of a guest for other programs: 29 (`vm.MaxPorts`), which is all that one controller has beside a console
  and the state port. A name: 64 bytes. The program looks each second for one that is not at its socket (`vm.redialEvery`).
- The port on which a guest reads its machine's state: one line waits for a guest that does not read, and what changes
  meanwhile is one line after it. What the guest writes to it is read a buffer at a time and dropped.
- The firmware's variables: a store of 4 MiB (`efivars.maxImage`), 2048 variables (`efivars.maxVars`), names of 1 KiB
  (`efivars.maxName`), and 32 nodes a boot option's path (`efivars.maxNodes`).

- What the guest finds at the metadata address: 64 connections at once for each card (`vm.defaultGuestBounds`); one past
  them is closed at once. Where that is the guest's setup, a request has 30 seconds to come whole, as a connection has between
  two, its head is at most about 16 KiB (`vm.maxGuestHead`, and what Go adds) and its body 128 KiB (`vm.maxGuestBody`), and a
  guest has a minute to take each piece of an answer. A service by host and port has 30 seconds to be reached. Once the guest
  has ended its side, the service has a minute for each further piece of its answer. Once the service has ended its side, the
  guest has 10 minutes to end its own. A service at a unix socket of yours has no bound of tyto's.
- The setup of a guest: `user_data`, `vendor_data.json` and `network_data.json` of 1 MiB each (`cloudinit.maxSeed`), held for as long as the
  node runs, and a report of 64 KiB (`cloudinit.maxPost`), which is read and dropped. The files beside them are streamed.

## A host's program

Where `serve --host-program` runs a program as a host's software:

- What the program writes: told to the machine at most 4 KiB at once (`software.maxWrote`), which keeps the last 64 KiB. What
  waits is what a pipe of the system holds, and the program waits past that.
- Text typed that the program has not read: what a pipe of the system holds. The rest is lost.
- The wait for a program's reaper to end it: 5 seconds (`software.reaperWait`), past which the reaper and the
  program's process group are killed.
- What is read of its output once it has ended: what the pipe holds then, and at most 1 MiB (`software.maxRest`) where a process
  that got away writes on.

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
- A path, as written and after substitution: 2 KiB (`scenariofile.maxPathText`); a login, an argument or a bundle: 256 bytes
  (`scenario.maxText`).
- A body or operand as encoded: 64 KiB (`scenariofile.maxEncoded`). Past it, the check fails as "bound exceeded".
- The operator status read: 1 MiB (`scenario.maxStatus`).
- A run: 15 min of the wall clock (`scenario.maxRunTime`).
- A logout or an abandon at the end of a run: 1 s (`scenario.logoutTime`), after which it is given up.

## The operator API

The operator is trusted: these bounds keep a mistake from exhausting the node.

- Each file that `--admin-token-file` or `--admin-read-token-file` names: 64 KiB (`secret.MaxFile` of libhootl), and each that
  `--admin-cert` or `--admin-key` names: 1 MiB. Past it, exit 2 at the start; while the node runs, the last good token or
  certificate stays in use.
- The tokens that may only read: 64 (`secret.MaxTokens`), as each request is compared with all of them. Past it, the same.
- A request body, for an act, a pin or a clock advance: 4 KiB (`operator.maxActBytes`). Past it, 413.
- A call of [the edge](guides/operator.md#a-plant-drives-the-machine): a body of 16 KiB (`edgeapi.MaxBody` of updraft), with
  64 cords, 16 circuits and 16 layers of air at most, and a driver's name of 64 bytes. A driver that is not heard for 10 s of
  real time (`edgeapi.Lease`) loses the machine.
- The links one `machine-links` sets: 256 (`nodeapi.MaxLinks`), past which it is a 400, in a body of 16 KiB
  (`nodeapi.MaxLinksBody`, 64 bytes a link). Past it, 413.
- The inputs one `machine-inputs` sets: 256 (`nodeapi.MaxInputs`), past which it is a 400, in a body of
  16 KiB (`nodeapi.MaxInputsBody`). Past it, 413.
- An alarm that `alarms-set` sets: a body of 16 KiB (`nodeapi.MaxAlarmBody`), past which it is a 413, with 8 logs, 16 properties,
  texts of 512 bytes and a `for` of 24 hours at most, 4096 bytes in all as JSON and at most 1024 keys that it waits for, past which it is a 400. A machine has
  256 alarms (`platform.MaxAlarms`), and those that were set wait for 16384 keys together (`machine.maxAlarmFits`), past which it
  is a 409.
- The numbers of a `PATCH` of `machine/identity`: 1 MiB (`operator.maxNumbersBytes`), as the file of `--identity`. Past it, 413.
- A `schedule-add`: 20 KiB (`operator.maxEntryBytes`, the body of `machine-links` or `machine-inputs` and 4 KiB for the rest). Past it, 413. The body
  of the entry's act is held to that act's own bound, past which it is a 400. A longer `machine-identity` is not to be scheduled.
- Schedule entries: 256 pending (`node.maxPending`), past which an add is a 409, and the 256 finished last (`node.maxKept`). So a
  schedule holds 8 MiB of bodies at most, and a read of `schedule` answers no more than that and what describes each entry.
- A question in GraphQL: a body of 32 KiB (`operator.maxQuestionBytes`), past which it is a 413. Past the next ones it is a
  400: 16 operations and fragments in all, fields within fields 16 deep, 1000 fields with the fragments written out, 30000
  visits of parts, keys, places and texts of lists, and some 2 MiB of answer (`gqlguard.MaxDefinitions`,
  `gqlguard.MaxDepth`, `gqlguard.MaxFields`, `gqlguard.MaxVisits` and `graph.maxAnswer`). A visit counts for
  one more with each 16 colons of the question outside its texts, and with each 64 bytes of names longer than 20. On a made-up machine of 3000 keys, 5000 places, 2000
  numbers, 256 alarms with 40 parts each and 200 limits the dearest questions known that are answered took a tenth of a second and allocated 11 to 72 MB each, and nothing stays once
  they are answered.
  The GraphQL library checks a question against the schema before most of these limits count, and goes on when the client leaves.
  So `gqlguard` refuses before, as `too-much`, one with a name of over 255 bytes, one whose uses of variables,
  spreads of fragments and lists, those of types too, come to over 1000, counted once for each operation and fragment, and one where they
  come to over 30000, counted once for each value in the variables and, but for the lists, for each text of the question. The dearest known that
  is checked, made for it, took 0.13 s and some 45 MB.
- A restore body: 80 MiB (`machine.MaxSnapshot` and `node.maxDurable`, the machine's 64 MiB and the 16 MiB durable
  state). Past it, 413.
  A `restore/check` takes the same. One body of the two is held at a time, and the next is not read until then.
- Pins: 256 (`pins.maxPins`), and 64 KiB of values in all (`pins.maxPinBytes`). Past either, 409.
- What the client in Go reads of one answer, a snapshot included: 16 MiB (`nodeapi.MaxAnswer`). Past it, the error is an
  `ErrTooBig`.
- What the client waits for the answer to a call whose context has no deadline: 10 s (`nodeapi.defaultLimit`), and for changes
  that it waits for, 10 s beyond that wait. Past it, the error is an `ErrNoAnswer`.
- The connections to a node that the client keeps open for its next requests: 16 (`nodeapi.keptOpen`). More are opened where they
  are needed, and closed after. One without a request is closed after 20 s.
- One clock advance: 24 h (`operator.maxAdvance`).
- The wait of `machine/changes`: 1 min (`nodeapi.MaxWait`), past which it is a 400. Calls that wait take 32 of the connections
  at most (`net/httpserver`), and one more is a 503.
- Connections at once: 64. The next waits to be accepted. This limit, that of a head and the deadlines below, but for that of
  a `restore`, are those of libhootl's `net/httpserver`.
- The head of a request: 64 KiB. Past it, 431.
- Deadlines:
  - 10 s to read a request's head, and as long for a TLS handshake;
  - 1 min to read the whole request, a restore's body included;
  - 10 s without a byte of the body of a `restore` or a `restore/check`, which others wait for (`operator.maxStall`);
  - 30 s for an idle connection;
  - 1 min for a client that reads nothing of its answer;
  - 2 s for the calls that still run as the node stops. Then their connections are closed, and `serve` waits for each to end.

What an advance costs grows with the signals that move, since the machine samples them at every second of the node's clock. An
hour over 2000 signals, nearly all of them noise, takes about 0.85 s, some 0.24 ms a tick, so an advance of 24 h takes about
20 s; the sensors that IPMI reads from them come on top. That is `BenchmarkAdvanceLong` of the `machine` package on a desktop
processor of 2025, which was busy with other work.

A machine with physics steps them at each of those seconds as well. For the test roost's server of 8 GPUs an hour takes about 11 ms
of a processor's time without them, some 30 ms at rest and 60 ms while its air never stays the same, so an advance of 24 h takes
1.5 s at the most, and at the speed of the wall clock a node spends less than 20 us a second on it (`BenchmarkPhysics`, on the same
processor). That is some 2 ms an hour for each part and supply. A hardware file may have far more of them: an hour of 1000 GPUs takes
about 2 s, and so an advance of 24 h most of a minute, in one call.

## Firmware updates

- An image, pushed or in a form: the set's `maxImage`, 256 MiB by default and at most 4 GiB. It is hashed as it streams and
  never held; one declared over it is refused unread, and the connection closes. A body of no declared length is answered
  411 unread, and so is any other write that is chunked.
- After an answer to a body that was not read whole, the connection takes what the client still sends and drops it, so that the
  client can read the answer: for 1 second at most (`https.maxLinger`), or one guard where that is shorter. It counts as open
  until then.
- A form: at most 4 parts, a part's head 8 KiB, its parameters and an extension part 4 KiB, 16 targets of at most 256
  bytes, and 64 KiB of the form's own framing besides the image.
- Reading an image: the guard renews at each read, and the whole may take no longer than its length at 1 MiB/s plus the
  guard, counted from the first read. A level move abandons it.
- A SimpleUpdate: a body of at most 16 KiB, an address of at most 1 KiB, and the form's bounds above for its targets. Its
  fetch: at most 3 redirects, a response head of 32 KiB, the image under the set's `fetch.maxImage`, at most 4 GiB, or
  where that is not given under `maxImage` as a pushed one, and the whole within the set's `fetch.limit`, 30 minutes
  at most and 2 by default, counted in real time. A level move, a controller reset or its client going ends it. One
  that the set has in the `background` has the same bounds, of which there is one per controller at most; its client's
  going does not end it, and a restore, a crash and the node's end do.
- Tasks held: 16 per controller. Expectations: 64. Runs kept: the last 64 finished, and a count of the rest.
- Images in a tree: 64, and so at most 64 sizes at which the hash of an image is read as it streams. A
  version: 256 bytes; versions in one image: 64.

## Accounts, settings and certificates

- A value a client writes: 4 KiB as the body writes it (`controller.maxValue`), a list among them. A list of texts, the kind
  `strings` of `stored-settings`: 64 elements, its nulls counted, each at most 512 bytes with its quotes (`controller.maxTexts`,
  `controller.maxText`). Past any, the family's `format` refusal.
- An account policy a client writes, a minimum or maximum password length or a lockout value: a whole number from 0 to
  1 Mi (`controller.maxPolicy`), the bound a captured value is used within. The session timeout a client writes: 30 to
  86400 seconds, as the DMTF schema bounds it. Past either, the family's refusal, which names the property and never
  the value.
- An attribute registry staged settings are judged by: 4096 attributes, each enumeration of at most 256 values
  (`capability.maxRegistered`, `capability.maxRegValues`). A registry past either is not read, each attribute is judged
  by its captured kind, and the run's validity says so.
- A text that a task's message takes from the capture's message registry: 4 KiB (`capability.maxText`). One past it is not
  known, and the message is served without it.
- A replacement certificate: its chain and key at most 16 KiB of PEM (`controller.maxServed`), as given and as kept; an
  RSA key of 2048 to 8192 bits. Past either, the family's refusal, which quotes none of it.
- A certificate that a client posts to a collection: 4 KiB of PEM (`controller.maxValue`) in a body of 8 KiB
  (`controller.maxCertificateBody`), and as many as the collection's `most`, at most 16. Past any, the family's refusal, which
  quotes none of it.

## Event logs and the event service

- A log's entries: its model's `capacity`, at most 4096 (`platform.MaxLogCapacity`); logs per controller: 8
  (`platform.MaxLogs`). Past its capacity a log that wraps drops its oldest, and one that stops appends nothing. A
  restore reads no more entries than the logs of a controller that is served hold together. A record that a client of IPMI adds is one entry
  of them, and holds 16 bytes.
- A log that lists its entries whole, once it is no longer as captured: 8 MiB of its collection, or of a page of it where the
  family pages it (`node.expandBytes`). Past it, the answer is that to an expand past its bounds, and each entry is still
  read by itself. The collection is put together before it is judged: an entry that a log appends holds some 6 KiB of text at
  most.
- Subscriptions: the set's `subscriptions`, at most 64. Past it, the family's limit refusal.
- A subscription's body: 4 KiB (`controller.maxSubscribe`), its destination 1 KiB (`controller.maxDestination`) and its
  context 256 bytes (`controller.maxContext`). Past any, the family's refusal, which never quotes the body.
- Events waiting for one destination: 128 (`controller.maxQueued`). Past it, that destination misses the event; no
  other waits on it.
- A push: the captured service's `DeliveryRetryAttempts` tries after the first, at most 10, started its
  `DeliveryRetryIntervalSeconds` apart, at most an hour; each waits the set's `timeout` of node time, at most 5 min, and
  at most 5 min of the wall where the node's clock stands still, for an answer, follows no redirect, and reads at most
  4 KiB of it (`controller.maxPushAnswer`). The node stopping ends it; a move to another level carries it, and what waits,
  to the controller at the new level.
- Streams at once: the set's `streams`, at most 16. Past it, 503. Events waiting for one stream's client: 128; a client
  that falls behind further is cut off. A controller reset, a restore, a move or the node stopping ends every stream.
- A controller that is down (booting, without AC, or crashed) logs and sends nothing: what the machine does meanwhile
  is lost to it, its pushes stop and drop what waits for them, and its streams end. One held across an act is down only
  where the act takes its power; otherwise it keeps its streams and pushes, and logs what happened meanwhile. A restore
  ends its subscriptions.

[roost: bounds.md]: https://github.com/sineferro/roost/blob/main/docs/bounds.md
[roost: bounds.md#authoring-aids]: https://github.com/sineferro/roost/blob/main/docs/bounds.md#authoring-aids
[roost: bounds.md#binding-a-capture]: https://github.com/sineferro/roost/blob/main/docs/bounds.md#binding-a-capture
[roost: bounds.md#importing-a-capture]: https://github.com/sineferro/roost/blob/main/docs/bounds.md#importing-a-capture
