# Capabilities

<!-- Generated from the capability registry by TestCapabilityReference in package platform. Do not edit it; rewrite it
with: go test ./platform -run '^TestCapabilityReference$' -update -->

A capability is a generic behaviour that a controller set switches on in its `capabilities`, by its name
with its parameters, or `{}` for none. A capability the set does not name does not run, and one named with no
value at all (`reset:`) is refused. A platform tree offers each capability any of its sets switches on, so a
scenario that `needs` one runs only on machines whose tree has it. The roost reference,
[roost.md](roost.md), documents the files around these.

Parameters take these forms:

- A path is absolute under `/redfish/v1`, or starts `{system}` or `{manager}`: the system
  resource the controller powers, or the manager its capture links as managing it. It has no `.` or `..` segment.
- A pointer is a JSON Pointer to one property below the body's root.
- A list or map holds at most 64 entries, and a value at most 512 bytes.

<!-- keys platform.Capabilities -->

- `reset`: switches a system's reset on, and gives the act each of its ResetTypes does over the defaults.
- `boot-override`: takes the system's boot override and next boot; the lists are the values it takes, the defaults where
  not given.
- `boot-order`: takes the system's boot order, a permutation of its boot options.
- `mirrored-boot-order`: is a resource that holds the boot order and mode as its own list of entries, written at
  `pointer` and `modePointer` and shown at the show pointers, those written where none is given; no mode is taken where
  no `modePointer` is.
- `staged-settings`: takes the settings `resource` holds at `attributes`, the system's BIOS and its attributes where not
  given, through the settings object it links: `object` names it, else it is the one linked below the system or the
  resource.
- `stored-settings`: keeps writes in the configuration store: every property at the top level of each resource but its
  annotations and identity, none within its objects, and each pointer wherever a captured body holds a value of its kind
  there.
- `post-code`: shows the host's post code at `pointer` of `resource`: `off` while it is off, `init` through its POST
  states in turn, and the captured code once it has booted.
- `virtual-media`: takes the insert and eject actions of the slots of `collection`, the system's where not given, for
  the transfer protocols named, an insert naming its protocol unless `protocolOptional`, when its image's scheme names
  it.
- `network-links`: shows each interface of `collection`, the system's EthernetInterfaces where not given, with the
  LinkStatus LinkDown while its cable is pulled, and as captured otherwise.
- `password-keeps-sessions`: leaves an account's sessions in place when its password changes, for a machine
  characterised that way; without it a change ends them.
- `reset-keeps-sessions`: leaves the Redfish sessions in place across a reset of the exposing controller, for a machine
  characterised that way, whose service saves them as it exits cleanly; without it a reset ends them.
- `desync`: makes the controller report state out of step with the machine's, for the effects it names.
- `surface-life`: gives each surface of the exposing controller a life of its own.
- `load`: gives the controller a load ladder, which its load climbs and falls.
- `firmware-update`: takes a firmware image pushed to the update service.
- `attestation`: measures the parts it names from the machine and shows the symptoms an operator arms on them.
- `event-log`: grows the controller's logs from the machine's events, by a model of each.
- `event-service`: sends what the event logs append as events, by push and on a stream: to each destination subscribed
  in the subscriptions its captured event service links, and to each client of its captured server-sent event stream.
- `certificate-replace`: replaces the certificate the controller's Redfish service presents, and keeps its private key,
  in clear, in every snapshot until a factory default.
- `machine-acts`: has the writes it states do machine acts.

## `reset`

`reset` switches a system's reset on, and gives the act each of its ResetTypes does over the defaults.

Each key of `acts` names a `ResetType`, and its value the act that type does. A key the system does not advertise is
never reached, and a `ResetType` it does not name does what its DMTF definition says. A system advertises the values its
reset action lists inline and those the `ActionInfo` it links to lists, a value either lists counting, as no capture yet
shows a controller that holds one list over the other.

<!-- keys platform.Reset -->

- `acts` (map of text to word); each value one of `on`, `off`, `shutdown`, `restart`, `nmi`, `button`, `host-reset`,
  `dc-cycle`, `ac-cycle`.

## `boot-override`

`boot-override` takes the system's boot override and next boot; the lists are the values it takes, the defaults where
not given. `targetAfterOnce` is what the target shows once a boot has taken a one-time override, or a factory default
any: none, the default, or keep, the target it had. Either way the next boot shows null.

Where a list is not given it takes the values the DMTF schema defines for the property. Where the set serves IPMI the
override is its [boot flags](../guides/ipmi.md#the-boot-flags) too, unless the set's `ipmi` [splits
them](roost.md#ipmi-1). A boot takes a `Once` override as it completes. `BootSourceOverrideEnabled` is then `Disabled`,
`BootSourceOverrideTarget` `None` and `BootNext` null; the mode stays. Where `targetAfterOnce` is `keep`, or the capture
lists allowable targets and `None` is not one of them, the target stays the one the boot took, so that a client's write
of what it reads is one the system lists; a write of `Once` alone then arms that target again. A factory default leaves
the target of an override as such a boot does. A `Continuous` override stays as it is, and one that a client disabled
keeps its target. An override that the capture shows armed stands from the start, and the first boot takes it. The
captured `BootNext` is null as soon as a client writes any of the override, unless that gives another.

<!-- keys platform.BootOverride -->

- `modes` (list of text).
- `enablements` (list of text).
- `targetAfterOnce` (text); one of `none`, `keep`; `none` where not given.

## `boot-order`

`boot-order` takes the system's boot order, a permutation of its boot options.

It takes no parameters: write it `{}`.

## `mirrored-boot-order`

`mirrored-boot-order` is a resource that holds the boot order and mode as its own list of entries, written at `pointer`
and `modePointer` and shown at the show pointers, those written where none is given; no mode is taken where no
`modePointer` is. An entry names a boot option by its device, the text after `deviceAfter` in the entry, found in the
option's display name; with none, an entry names no option.

<!-- keys platform.MirroredBootOrder -->

- `resource` (text).
- `pointer` (text).
- `modePointer` (text).
- `showPointer` (text).
- `showModePointer` (text).
- `modes` (list of text).
- `deviceAfter` (text).

## `staged-settings`

`staged-settings` takes the settings `resource` holds at `attributes`, the system's BIOS and its attributes where not
given, through the settings object it links: `object` names it, else it is the one linked below the system or the
resource. `livePatch` says whether a write of the current settings is staged or refused, `copy` whether the settings
object shows the changes alone or every setting, and `applyOn` whether they apply at the next POST or at once. Where the
settings name an attribute registry the capture holds, it judges each write in place of `enumerations`, and the
setting's captured kind too, so a value either refuses is refused; a password reads back as null. Elsewhere each
setting's captured kind and `enumerations` do.

<!-- keys platform.StagedSettings -->

- `resource` (text).
- `attributes` (text).
- `object` (text).
- `livePatch` (text); one of `stage`, `refuse`; `stage` where not given.
- `copy` (text); one of `delta`, `full`; `delta` where not given.
- `applyOn` (text); one of `next-post`, `immediate`; `next-post` where not given.
- `enumerations` (map of text to list of text): `enumerations` are the values each BIOS attribute takes where it is an
  enumeration, by the attribute's name.
- `applyFailure` (object): `applyFailure` is how an apply an operator fails shows, refused with `applyOn: immediate`;
  none where the set states none.

The members of `applyFailure`:

<!-- keys platform.ApplyFailure -->

- `messages` (list of text): `messages` are the ids of the messages a failed apply may show, at most 8; an operator arms
  one by its id.
- `settings` (text): `settings` is `kept` where the staged settings outlive the failure and `emptied` where it empties
  them.

## `stored-settings`

`stored-settings` keeps writes in the configuration store: every property at the top level of each resource but its
annotations and identity, none within its objects, and each pointer wherever a captured body holds a value of its kind
there.

It never keeps an annotation or the properties `Id`, `Name`, `Description`, `Password`, and no resource at or under
`/redfish/v1/AccountService/Accounts`, `/redfish/v1/SessionService/Sessions`. It names at least one resource or pointer.

<!-- keys platform.StoredSettings -->

- `resources` (list of text).
- `pointers` (list of object).

Each entry of `pointers`:

<!-- keys platform.StoredPointer -->

- `pointer` (text).
- `kind` (text); one of `boolean`, `number`, `string`.

## `post-code`

`post-code` shows the host's post code at `pointer` of `resource`: `off` while it is off, `init` through its POST states
in turn, and the captured code once it has booted.

<!-- keys platform.PostCode -->

- `resource` (text).
- `pointer` (text).
- `off` (text).
- `init` (list of text).

## `virtual-media`

`virtual-media` takes the insert and eject actions of the slots of `collection`, the system's where not given, for the
transfer protocols named, an insert naming its protocol unless `protocolOptional`, when its image's scheme names it. An
eject keeps the image and protocol shown where `ejectKeepsImage` says so.

<!-- keys platform.VirtualMedia -->

- `collection` (text).
- `protocols` (list of text); each one of `CIFS`, `FTP`, `HTTP`, `HTTPS`, `NFS`, `SCP`, `SFTP`, `TFTP`.
- `protocolOptional` (true or false).
- `ejectKeepsImage` (true or false).

## `network-links`

`network-links` shows each interface of `collection`, the system's EthernetInterfaces where not given, with the
LinkStatus LinkDown while its cable is pulled, and as captured otherwise. An interface whose captured body holds no
LinkStatus, or a null one, is shown as captured.

<!-- keys platform.NetworkLinks -->

- `collection` (text).

## `password-keeps-sessions`

`password-keeps-sessions` leaves an account's sessions in place when its password changes, for a machine characterised
that way; without it a change ends them.

It takes no parameters: write it `{}`.

## `reset-keeps-sessions`

`reset-keeps-sessions` leaves the Redfish sessions in place across a reset of the exposing controller, for a machine
characterised that way, whose service saves them as it exits cleanly; without it a reset ends them. It holds for the
operator's reset, the manager's graceful restart and a Cold Reset over IPMI. A forced restart, a loss of AC, a factory
default, the boot of a controller whose own image was dark until its part was replaced, a restart of one that its load
had hung and a reset that finds the service stuck are no clean exit, and end them all the same, as do a move to another
level and the node's own restart after a panic. No reset keeps an IPMI session.

It takes no parameters: write it `{}`.

## `desync`

`desync` makes the controller report state out of step with the machine's, for the effects it names.

A set holds one rule for an effect. A deferred rule names `until` and a dropped one does not; a rule that waits for
`host-reset`, `dc-cycle` or `power-on` needs a controller that powers a computer, and a power-on never waits for a
power-on. An effect of power or a reset reports the truth, since a believed power state needs a second machine. A
`pattern` gives `every` or `probability`, never both, and `offset` goes only with `every`, below it. A deferred effect
lands as its event happens, in order with every other write, and a later write of the controller's to one of its keys
supersedes it.

<!-- keys platform.Desync -->

- `effects` (list of object): `effects` are the rules, one for each effect the controller may desync.

Each entry of `effects`:

<!-- keys platform.DesyncEffect -->

- `effect` (text): `effect` is the machine's act as a controller issues it; one of `power-on`, `power-off`,
  `power-cycle`, `boot-override`, `boot-order`, `settings`, `media`, `firmware-write`.
- `outcome` (text): `outcome` is dropped, where the success answer stands and nothing is done, or deferred, where it is
  done at `until`; one of `dropped`, `deferred`.
- `until` (text): `until` is the event a deferred effect waits for: of the controller's own computer, of the controller
  itself for controller-reset, and for ac-cycle of the node's mains, an AC cycle of any computer or the mains restored;
  one of `host-reset`, `dc-cycle`, `ac-cycle`, `controller-reset`, `power-on`.
- `reports` (text): `reports` is what the controller shows of an effect it desyncs: the truth, or the value that was
  asked, which only a stored value can show; one of `truth`, `asked`.
- `pattern` (object): `pattern`, when given, makes the rule apply on its own; without it the rule applies only when
  armed.

The members of `pattern`:

<!-- keys platform.DesyncPattern -->

- `every` (integer): `every` is the period: one attempt of `every` desyncs.
- `offset` (integer): `offset` is which attempt of the period, counting from 0.
- `probability` (number): `probability` is the chance an attempt desyncs, above 0 and at most 1.

## `surface-life`

`surface-life` gives each surface of the exposing controller a life of its own.

A surface is up, stuck, crashed, restarting or stale. A stuck surface takes no connection and answers nothing, a crashed
or restarting one refuses connections on Linux and elsewhere takes them and resets them (over IPMI it refuses on Linux
where the kernel lets it, and else drops what comes), and a stale one answers from a copy of its controller's state
taken as it went stale. A crashed surface restarts after `restart`, and a state with a `for` ends when it is over; with
none it holds until the operator ends it or the controller resets. A crash ends every Redfish session, and so does a
restart of a stuck surface, which is killed; a clean restart, `restarting` by itself, keeps them. A trigger is tried
only while the surface is up and counts afresh when its state ends. The first trigger that fires wins. A `connections`
count must be below the connection cap of the controller's family, and a `sessions` count below its session cap. Only
the exposing controller has a surface. The set names `redfish`, `ipmi` or both: `ipmi` only where it serves IPMI over
LAN. `connections` is of `redfish` alone and `sessions` of `ipmi` alone.

<!-- keys platform.SurfaceLife -->

- `redfish` (object): `redfish` is the life of the controller's `redfish` service.
- `ipmi` (object): `ipmi` is the life of the `ipmi` over LAN that the controller's set states. Every whole number under
  it, as requests, connections and sessions, is held to the forms of an event-log number.

The members of `redfish`:

<!-- keys platform.Surface -->

- `restart` (duration): `restart` is how long a surface takes to come back after a crash: over zero and at most an hour,
  with no default.
- `triggers` (list of object): `triggers` are tried in order while the surface is up, and the first to fire wins; at
  most 8.

Each entry of `triggers`:

<!-- keys platform.SurfaceTrigger -->

- `when` (object): `when` is the load that fires the trigger.
- `state` (text): `state` is the state the surface goes to; one of `stuck`, `crashed`, `restarting`, `stale`.
- `for` (duration): `for` ends the state, after which a stuck or crashed surface restarts and a stale one catches up:
  over zero and at most a day, and never with restarting, which the surface's `restart` ends. Without it the state holds
  until the operator or a reset of the controller ends it.

The members of `when`:

<!-- keys platform.SurfaceWhen -->

- `requests` (integer): `requests` fires on the request that makes more than this many within the trailing `within` of
  node time: from 1 to 65536. Over IPMI the messages of a login, a ping and what is dropped are no requests.
- `within` (duration): `within` is the window of `requests`: over zero and at most an hour.
- `connections` (integer): `connections` fires when an accepted connection makes more than this many open at once: from
  1 to 65536, and below the connection cap of the controller's family.
- `sessions` (integer): `sessions` fires when a login over IPMI makes more than this many sessions open at once: from 1,
  and below the session cap of the controller's family, which is at most 63.

The members of `ipmi` are those of `redfish` of `surface-life` above.

## `load`

`load` gives the controller a load ladder, which its load climbs and falls.

Thresholds are the platform's data; each step's `when` holds as a surface trigger's does, counting the connections of
the process up now. A step holds what its time and load leave it, and steps down by itself on the node clock, with no
request needed. The exposing controller's slow and refusing steps answer in its listener's place, and its silent and
stuck states hold connections as a stuck surface does; where its set states no `surface-life`, its surface restarts as
long as it boots. A last state that recovers restarts the surface at once, its connections reset, until the controller's
reboot ends it. An act that sets the surface, or a trigger that fires, replaces the state its load reached. A relayed
controller's ladder states no `connections`, an exposing controller's step above a silent one counts only `connections`,
and a `connections` count must be below the connection cap of the controller's family. Only on Linux does a silent state
notice a client it holds that leaves, so that the connection stops counting; on other unix systems a silent step reached
by `connections` should state `for`, or it holds until an act ends it.

<!-- keys platform.Ladder -->

- `slow` (object): `slow` answers each request `delay` later.
- `refusing` (object): `refusing` answers each request with the controller's own error at `status`, 503 by default or
  429, which states `retryAfter`.
- `silent` (object): `silent` takes connections and reads nothing from them; a step above it counts the connections
  alone.
- `last` (object): `last` is the state the ladder ends in, which states `recovers` and no `for`.
- `servedOnly` (true or false): `servedOnly` counts only the requests the controller answers with anything but 404, a
  401 or 403 among them; without it every request counts.
- `scope` (text): `scope` is where a stuck last state holds: `surface`, the default, where a reset of the controller
  also ends it, or `controller`, where only the acts of `clears` do; one of `surface`, `controller`.
- `clears` (list of text): `clears` are the acts that end a state the load reached, each once: `manager-reset` (through
  the Redfish service, while it answers), `controller-reset` and `ac-cycle`, every one by default. Self-recovery always
  ends it; each one of `manager-reset`, `controller-reset`, `ac-cycle`.

The members of `slow`:

<!-- keys platform.LadderStep -->

- `when` (object): `when` is the load that reaches the step, as a surface trigger states it.
- `for` (duration): `for` ends the step after this long: over zero and at most a day.
- `delay` (duration): `delay` is how much later a slow step answers: over zero and at most an hour.
- `status` (integer): `status` is a refusing step's status: 503 or 429.
- `retryAfter` (duration): `retryAfter` is the `Retry-After` of a 429, in whole seconds from 1s to a day.
- `recovers` (number): `recovers` is the chance the last step recovers by itself: from 0 to 1.

The members of `when` are those of `when` of `surface-life` above.

The members of `refusing` are those of `slow` of `load` above.

The members of `silent` are those of `slow` of `load` above.

The members of `last` are those of `slow` of `load` above.

## `firmware-update`

`firmware-update` takes a firmware image pushed to the update service.

A controller with it takes an image pushed to the update service's `HttpPushUri` as the request body, or to its
`MultipartHttpPushUri` as the `UpdateFile` part of a form, and answers 202 with a `Location` for the task it made. The
image is hashed as it streams and kept nowhere. What its SHA-256 digest names is the operator's expectation of it, else
the tree's `images.yaml`: the versions it sets in the pending slots of the parts the controller flashes, or the refusal
it is refused with. Where any digest is stated, an image none names is refused as `mismatch`; where none is, it is taken
and sets no version. A `SimpleUpdate` action is unsupported unless `fetch` is given. With it the controller fetches the
image the action names over HTTP or HTTPS, with no check of the certificate, no proxy and none of the client's
credentials, and following at most three redirects, each to a protocol it takes and an address with no login, and
answers when the fetch is done: the image is judged as a pushed one is. A fetch that fails for any reason, a body over
`maxImage`, one cut off and one framed only by the connection's close included, is refused as `fetchFailed`, which says
nothing of the cause. A protocol the action names that `fetch` does not take, or one the action does not advertise,
inline or in its `ActionInfo`, where it advertises any, is refused as the family refuses a value outside its list, and
an address that is not one the controller can read, one with no scheme or whose scheme is not the protocol's included,
as one of the wrong form, before anything is fetched. A refusal that repeats the address leaves out any login it holds.
A form's parameters and a `SimpleUpdate` may name `Targets`, the inventory resources an update is for. Where `targets`
is given, a target whose resource the controller's binding shows the version of no slot of is refused in that form,
before a `SimpleUpdate` fetches anything, and an update writes only the slots its targets name, refused as `mismatch`
where its image sets none of them; an empty target names nothing.

<!-- keys platform.FirmwareUpdate -->

- `maxImage` (integer): `maxImage` is the most bytes of an image, at most 4 GiB; 256 MiB where not given.
- `fetch` (object): `fetch` lets a SimpleUpdate name an image to fetch, as `protocols`, which are among `HTTP` and
  `HTTPS`, and `limit`, the most a fetch may take, at most 30m and 2m where not given. The fetch finishes before the
  update is answered.
- `task` (object): `task` is where the tasks of updates are made, as `collection` and `type`; the service's own where
  not given.
- `refusals` (map of text to object): `refusals` are the forms an update is refused in, by name; each is `now` (an
  answer in the family's forms: a `status`, a `form` of `empty` or `redfish`, and a `messageId`) or `task` (a task that
  ends in an exception, in a `phase` of `transfer`, `verify`, `apply` or `activate`, holding `messages` by id).
- `mismatch` (text): `mismatch` names the refusal for an image no digest names.
- `busy` (text): `busy` names the refusal for an update begun while another runs.
- `tooLarge` (text): `tooLarge` names the refusal for an image over `maxImage`.
- `fetchFailed` (text): `fetchFailed` names the refusal for an image that could not be fetched, whatever the cause;
  where not given, a task that ends in `Update.1.0.TransferFailed` in the transfer.
- `targets` (text): `targets`, where given, has the controller honour the targets an update's request names: it names
  the refusal for a target, a resource, that shows no firmware the controller flashes, and an update writes only the
  firmware its targets name, all its image sets where they name none. Where it is not given, the request's targets are
  read under their bounds and ignored.
- `phases` (object): `phases`, where given, has an accepted update run in phases on the node clock, each showing its
  messages in the `task`, in place of completing at once. `phases` that state no message and no time are refused.
- `lock` (list of text): `lock` is what the controller refuses, in the `busy` form, while an update verifies or applies:
  `manager-reset`, its own Manager's reset action, and `writes`, every other write but the update's own. Nothing is
  locked where it is not given, as the standard has it; it is stated only with phases and a `busy` form that answers
  `now`, and is never empty.

The members of `fetch`:

<!-- keys platform.UpdateFetch -->

- `protocols` (list of text).
- `limit` (duration).

The members of `task`:

<!-- keys platform.UpdateTask -->

- `collection` (text).
- `type` (text).

Each entry of `refusals`:

<!-- keys platform.UpdateRefusal -->

- `now` (object).
- `task` (object).

The members of `task`:

<!-- keys platform.TaskRefusal -->

- `phase` (text).
- `messages` (list of text).

The members of `phases`:

<!-- keys platform.PhaseSet -->

- `transfer` (object).
- `verify` (object).
- `apply` (object).
- `activate` (object).

The members of `transfer`:

<!-- keys platform.TransferPhase -->

- `messages` (list of text).

The members of `verify`:

<!-- keys platform.VerifyPhase -->

- `for` (duration).
- `messages` (list of text).

The members of `apply`:

<!-- keys platform.ApplyPhase -->

- `for` (duration).
- `messages` (list of text).

The members of `activate`:

<!-- keys platform.ActivatePhase -->

- `messages` (list of text).

## `attestation`

`attestation` measures the parts it names from the machine and shows the symptoms an operator arms on them. A part's
integrity resource shows its measurements as captured while its serial and the active versions of its firmware are those
the node started with, and drawn from them once either moves. An integrity resource it does not name is served as
captured.

<!-- keys platform.Attestation -->

- `parts` (list of object): `parts` are the parts measured, at most 64.

Each entry of `parts`:

<!-- keys platform.AttestedPart -->

- `part` (text): `part` is the part's id in the hardware model.
- `integrity` (text): `integrity` is the path of the integrity resource its measurements are reported in, which no other
  part names.
- `shows` (list of object): `shows` are the values each symptom shows while it stands, at most 64.

Each entry of `shows`:

<!-- keys platform.SymptomForm -->

- `symptom` (text): `symptom` is the symptom the form shows for; one of `mismatch`, `missing-certificate`, `recovery`.
- `at` (text): `at` is the place it shows at, as path#pointer.
- `value` (text): `value` is the text it shows there.

## `event-log`

`event-log` grows the controller's logs from the machine's events, by a model of each. A log starts with the entries its
capture holds, oldest first, and appends an entry for each event of the machine its triggers match, dated by the
controller's clock, which is the node's until a client sets it over IPMI or at its DateTime; an operator's act appends
one by its name. The DateTime of its service shows that clock, where no client writes it. A log the set does not name is
served as captured and never grows. Every whole number under it, as capacity, sensorNumber and eventType, is decimal
digits with no leading zero, or 0x and lowercase hexadecimal digits: 1_000, +8 and 010 are refused. Two logs whose
service names one LogService are refused, by roost check, and by a controller where {system} or {manager} makes them one
path.

<!-- keys platform.EventLog -->

- `logs` (map of text to object): `logs` are the logs modelled, by a name of their own, from 1 to 8; an operator's act
  names a log by it.

Each entry of `logs`:

<!-- keys platform.LogModel -->

- `service` (text): `service` is the path of the LogService the log is.
- `capacity` (integer): `capacity` is the most entries it holds, from 1 to 4096.
- `full` (text): `full` is what it does when full: `wrap` drops its oldest entry, `stop` appends nothing more.
- `firmwareClears` (true or false): `firmwareClears` empties it, its ids starting again, when the controller's own
  firmware changes.
- `type` (text): `type` is the OData type of the entries it appends, `#LogEntry.v1_15_0.LogEntry` where not given.
- `entries` (map of text to object): `entries` are the entries it appends, by a name of their own, at most 64; where
  several match one event, they append in the order of their names.

Each entry of `entries`:

<!-- keys platform.LogEntry -->

- `on` (list of object): `on` are the events that append it, at most 8; with none, only an operator's act does.
- `entryType` (text): `entryType` is the entry's type: `SEL`, `Oem`, or the generic event entry's.
- `severity` (text): `severity` is the entry's severity: `OK`, `Warning` or `Critical`.
- `message` (text): `message` is the text of its message.
- `messageId` (text): `messageId` is its MessageId, where given.
- `messageArgs` (list of text): `messageArgs` are the arguments of its message, at most 8.
- `event` (object): `event` is the event a SEL entry records, where given.

Each entry of `on`:

<!-- keys platform.LogTrigger -->

- `key` (text): `key` is the machine key whose change appends the entry, such as `host.power`, or `f:board.absent` for a
  fault.
- `to` (text): `to` is the value `key` takes that appends it; any value where not given.
- `gone` (true or false): `gone` appends it as `key` goes, in place of `to`.
- `event` (text): `event` is an event of the controller's own in place of `key`: `controller-reset`, or `log-cleared`, a
  client's clear of the log the entry is of.

The members of `event`:

<!-- keys platform.LogEvent -->

- `generator` (text): `generator` is the GeneratorId of what raised it.
- `sensorType` (text): `sensorType` is the type of the sensor it is of.
- `sensorNumber` (integer): `sensorNumber` is the number of its sensor, from 0 to 255.
- `eventType` (integer): `eventType` is its event type, from 0 to 255.
- `direction` (text): `direction` is `assert` or `deassert`.
- `data` (text): `data` is its event data, one to three bytes in hex.

## `event-service`

`event-service` sends what the event logs append as events, by push and on a stream: to each destination subscribed in
the subscriptions its captured event service links, and to each client of its captured server-sent event stream. A push
that fails is tried again as the captured service states it.

<!-- keys platform.EventService -->

- `service` (text): `service` is the path of the event service, where the controller's own is not the one the service
  root links.
- `subscriptions` (integer): `subscriptions` is the most subscriptions it holds at once, from 1 to 64.
- `streams` (integer): `streams` is the most stream clients it serves at once, from 1 to 16.
- `timeout` (duration): `timeout` is how long a push waits for its answer: over zero and at most 5m of node time.

## `certificate-replace`

`certificate-replace` replaces the certificate the controller's Redfish service presents, and keeps its private key, in
clear, in every snapshot until a factory default. It takes the certificate service's ReplaceCertificate action at the
target the captured service advertises, for the certificate at `certificate`: a CertificateString holding a PEM
certificate and its matching private key, an RSA key of 2048 to 8192 bits, an ECDSA key on P-256, P-384 or P-521, or an
Ed25519 key. Each new connection is presented the replacement; one already open keeps its own. A replacement survives a
reset, and refuses a move to a level whose set does not replace that certificate until a factory default restores the
captured one. No refusal quotes a value.

<!-- keys platform.CertificateReplace -->

- `certificate` (text): `certificate` is the path of the captured certificate the service presents; `{manager}` or
  `{system}` may start it.

## `machine-acts`

`machine-acts` has the writes it states do machine acts.

A form whose `path` is an action takes a POST whose body holds `value` at `pointer` and nothing else; one whose `path`
is a resource takes a PATCH setting `value` there, through every gate a write passes, and refuses another value as the
family refuses one outside its list. Any other request is answered as where no form is stated. A form that gives
`method` is taken by that method alone, an action by a PATCH whose body holds `value` at `pointer` and nothing else, and
a resource likewise by a POST, each through the gates an action passes, and an action its owner does not list is not
found by either method. A `method` the captured `Allow` of the resource excludes is refused. An `ac-cycle`, here or of a
`reset` type, is done as the operator's AC cycle is, once the write is answered: the controllers lose their power and
answer nothing until their boot ends. Only the BMC hands an AC cycle on: on a relayed controller's set it is refused.

<!-- keys platform.MachineActs -->

- `acts` (list of object): `acts` are the forms, each of one write.

Each entry of `acts`:

<!-- keys platform.MachineAct -->

- `path` (text): `path` is an action's target, taken by a POST, or a resource, a write of which is taken by a PATCH.
- `pointer` (text): `pointer` is where the body holds the value that names the act: the action's parameter, or the
  property written.
- `value` (text): `value` is the text the body holds there.
- `act` (word): `act` is what the form does, as a reset act.
- `method` (text): `method`, where given, is the one method, POST or PATCH, that takes the form, in place of the one its
  path implies.
