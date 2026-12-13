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
- `stored-settings`: keeps writes in the configuration store: every property of each resource but its annotations and
  identity, and each pointer wherever a captured body holds a value of its kind there.
- `post-code`: shows the host's post code at `pointer` of `resource`: `off` while it is off, `init` through its POST
  states in turn, and the captured code once it has booted.
- `virtual-media`: takes the insert and eject actions of the slots of `collection`, the system's where not given, for
  the transfer protocols named, an insert naming its protocol unless `protocolOptional`, when its image's scheme names
  it.
- `password-keeps-sessions`: leaves an account's sessions in place when its password changes, for a machine
  characterised that way; without it a change ends them.
- `desync`: makes the controller report state out of step with the machine's, for the effects it names.
- `surface-life`: gives each surface of the exposing controller a life of its own.
- `firmware-update`: takes a firmware image pushed to the update service.

## `reset`

`reset` switches a system's reset on, and gives the act each of its ResetTypes does over the defaults.

Each key of `acts` names a `ResetType`, and its value the act that type does. A key the system does not advertise is
never reached, and a `ResetType` it does not name does what its DMTF definition says.

<!-- keys platform.Reset -->

- `acts` (map of text to word); each value one of `on`, `off`, `shutdown`, `restart`, `nmi`, `button`, `host-reset`,
  `dc-cycle`.

## `boot-override`

`boot-override` takes the system's boot override and next boot; the lists are the values it takes, the defaults where
not given.

Where a list is not given it takes the values the DMTF schema defines for the property.

<!-- keys platform.BootOverride -->

- `modes` (list of text).
- `enablements` (list of text).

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
object shows the changes alone or every setting, and `applyOn` whether they apply at the next POST or at once.

<!-- keys platform.StagedSettings -->

- `resource` (text).
- `attributes` (text).
- `object` (text).
- `livePatch` (text); one of `stage`, `refuse`; `stage` where not given.
- `copy` (text); one of `delta`, `full`; `delta` where not given.
- `applyOn` (text); one of `next-post`, `immediate`; `next-post` where not given.
- `enumerations` (map of text to list of text): `enumerations` are the values each BIOS attribute takes where it is an
  enumeration, by the attribute's name.

## `stored-settings`

`stored-settings` keeps writes in the configuration store: every property of each resource but its annotations and
identity, and each pointer wherever a captured body holds a value of its kind there.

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

## `password-keeps-sessions`

`password-keeps-sessions` leaves an account's sessions in place when its password changes, for a machine characterised
that way; without it a change ends them.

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
or restarting one refuses connections on Linux and elsewhere takes them and resets them, and a stale one answers from a
copy of its controller's state taken as it went stale. A crashed surface restarts after `restart`, and a state with a
`for` ends when it is over; with none it holds until the operator ends it or the controller resets. A trigger is tried
only while the surface is up and counts afresh when its state ends. The first trigger that fires wins. A `connections`
count must be below the connection cap of the controller's family. Only the exposing controller has a surface.

<!-- keys platform.SurfaceLife -->

- `redfish` (object): `redfish` is the life of the controller's `redfish` service.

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
  node time: from 1 to 65536.
- `within` (duration): `within` is the window of `requests`: over zero and at most an hour.
- `connections` (integer): `connections` fires when an accepted connection makes more than this many open at once: from
  1 to 65536, and below the connection cap of the controller's family.

## `firmware-update`

`firmware-update` takes a firmware image pushed to the update service.

A controller with it takes an image pushed to the update service's `HttpPushUri` as the request body, or to its
`MultipartHttpPushUri` as the `UpdateFile` part of a form, and answers 202 with a `Location` for the task it made. The
image is hashed as it streams and kept nowhere. What its SHA-256 digest names is the operator's expectation of it, else
the tree's `images.yaml`: the versions it sets in the pending slots of the parts the controller flashes, or the refusal
it is refused with. Where any digest is stated, an image none names is refused as `mismatch`; where none is, it is taken
and sets no version. A `SimpleUpdate` action is unsupported unless `fetch` is given. With it the controller fetches the
image the action names over HTTP or HTTPS, with no check of the certificate, no proxy and none of the client's
credentials, and following at most three redirects to a protocol it takes, and answers when the fetch is done: the image
is judged as a pushed one is. A fetch that fails for any reason, a body over `maxImage`, one cut off and one framed only
by the connection's close included, is refused as `fetchFailed`, which says nothing of the cause. A protocol the action
names that `fetch` does not take is refused as the family refuses a value outside its list, and an address that is not
one the controller can read, one with no scheme or whose scheme is not the protocol's included, as one of the wrong
form, before anything is fetched. A refusal that repeats the address leaves out any login it holds.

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
