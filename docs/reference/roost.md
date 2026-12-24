# Roost reference

A roost is a directory that holds one site's characterization data: its families, platform trees, machines, scenarios,
tools and sanitizer rule files, beside its captures. This page lists every file a roost holds and every key each file takes.
[first-roost.md](../guides/first-roost.md) builds one from nothing; [capabilities.md](capabilities.md) lists the
capabilities a controller set switches on; [glossary.md](glossary.md) defines the terms.

A test, `TestSchemaReference` in package `roost`, holds this page to the decoders: it fails when a key any roost file
decodes is missing here, or when this page names a key no decoder has. Each key table follows a hidden marker naming
the block it documents.

## Layout

```
roost.yaml                                   marks the directory a roost
.gitignore                                   keeps captures/raw/ and captures/sanitized/ out of the roost's history
families/<family>.yaml                       a family: a baseline, what it adds, its rules
sanitizer/<name>.yaml                        a sanitizer rule file, which may only make sanitizing stricter
platforms/<tree>/topology.yaml               the controllers and their joins
platforms/<tree>/bundles/<bundle>.yaml       a level for each controller, a version for each firmware
platforms/<tree>/hardware.yaml               the machine: parts, power, signals, wiring, statechart, hosts
platforms/<tree>/divergences.yaml            stated differences from the hardware (optional)
platforms/<tree>/states.yaml                 the named states a capture of the tree may show (optional)
platforms/<tree>/firmware-steps.yaml         which bundle a move may take the node to from which (optional)
platforms/<tree>/images.yaml                 the firmware images an update service is pushed, by digest (optional)
platforms/<tree>/emulation/<controller>.yaml  how a controller's own firmware image is run on an emulated board (optional)
platforms/<tree>/controllers/<controller>/<level>.yaml  a controller set: its key, where its templates come from, its
                                             capabilities and its hand-written binding rows
machines/<machine>.yaml                      a machine: the oracle a test builds its fixture from
scenarios/<scenario>.yaml                    a scenario: steps run against every machine that has what it needs
tools/<tool>.yaml                            a tool under test: how it is built or found, run, and what it writes
tools/<tool>/                                the sources a tool's build copies (optional)
goldens/<name>                               the output a client or tool step's standard output must equal (optional)
captures/sanitized/<name>/                   a sanitized capture, which a set may name
captures/                                    other captures, which no roost check reads
```

`tyto roost init DIR` makes the marker, the `.gitignore` and the `families` and `platforms` directories. The other
directories are optional; a roost without one has none of its kind.

### Rules every file follows

- A file is one YAML document. Anchors, aliases, merge keys, tags outside the core schema and a key given twice are
  refused.
- Decoding is strict: a key this page does not list is refused, and so is a value of the wrong type.
- A whole number is decimal digits with no leading zero, or `0x` and hexadecimal digits, as `0x3d`. Any other form,
  as `010`, `00`, `0o10`, `0b1`, `1_0` or `+8`, is refused at its place, so `010` is never read as 8. A `-` is refused
  where the value is a count, a size or an offset, which none is below zero.
- Every file opens with `apiVersion` and `kind`, below. A file of another kind or version is refused.
- A key is camelCase (`perPage`, `shutdownTime`). A word a value takes and a name the author chooses are
  kebab-case (`as-captured`, `host-boot-complete`, `duplicate-name`). A map key that is a word, as the capabilities of
  a controller set (`virtual-media`), the surfaces of `numbers`, the events of a statechart's `parentEvents` and the
  `auth` words of a tool's `run.auth`, follows the word rule, not the key rule.
- A name in the layout (a family, tree, bundle, machine, scenario or tool file name, a controller, a level) starts with a
  letter or digit and holds letters, digits, `.`, `_` and `-`, at most 128 of them; a tool's, and its source
  directory's, at most 64.
- A file or directory whose name starts with `.` is skipped and does not count toward a limit. Anything else that is not
  laid out as above is refused, and so is a symbolic link where a kind's directory belongs.
- Errors name the file and a fixed reason, at most with an id the file declares, such as a controller's. They never
  quote a value.

<!-- keys platform.Header -->

| Key | Holds |
|---|---|
| `apiVersion` | `tyto/v1`, the one version this build reads; any other is refused |
| `kind` | the file's kind, named in each part below |

### Compatibility

Every file of a roost names its format with `apiVersion: tyto/v1`. This is an aim, not a guarantee: tyto tries hard to
keep it, and where it cannot, the format moves to a new version and the release notes give the migration path. Under the
aim, a roost that `roost check` passes under one tyto passes under every later one, unless passing it was a bug that the
release notes name. The format grows only by new optional keys, new kinds of file in new places, new words in a closed
list (a capability, a need, a value) and higher limits, and a key a file leaves out keeps the meaning it had before.
Within `tyto/v1` no key, kind or word is renamed, removed or made required,
no value changes its type or its meaning, no limit falls, and no form written inside a value (a place
`<path>#<pointer>`, a stated source, a signal, constraint or guard expression, a firmware key
`<kind>[/<class>].<firmware>`, a placeholder `{name}`, `{$name}` or `${name}`) is read differently. tyto's own `base`
rule file and `dmtf` baseline may change between releases: a roost rule that `base` comes to cover is reported, not
refused, and a new value a node needs has a default in the baseline. Decoding stays strict: a tyto refuses a key, kind,
word or version it does not know, so a roost that uses something added later is refused by an older tyto, by file and
fixed reason, never read in part: an error names the file and the kind of fault, not the key, since a key is file
content and errors never quote file content. An IPMI value that its own rules refuse is the exception: the error names
its place, of the format's own keys and indexes alone. One of the wrong type, and a key there is not, name no place
there either. Client names, their options and operator acts that a scenario names follow the harness and the operator
API, not this rule. A tool's placeholders and their meaning follow this rule; what a tool does is the roost's own. A
change this rule does not allow waits for `tyto/v2`, which comes with a way to move a roost to it.

A machine, a scenario's requests and every key of a profile but `ipmi` describe the Redfish surface. A second surface
comes as new keys and new kinds of file, never as a change to these. The keys of IPMI over LAN are the first: `ipmi` in a
profile and `ipmi` in a controller set. [The IPMI guide](../guides/ipmi.md) says what a node does with them.

### Limits

| What | At most |
|---|---|
| `roost.yaml` | 4 KiB |
| a family or scenario file | 384 KiB |
| families, scenarios | 256 files each, 16 MiB each in all |
| a machine file | 32 MiB; 2 Mi YAML nodes, 16384 entries in one mapping or sequence, 64 levels deep |
| machines | 256 files, 256 MiB and 16 Mi YAML nodes in all |
| a tool file | 64 KiB |
| tool files | 64, 1 MiB in all |
| a golden | 4 MiB |
| goldens | 256 files, 64 MiB in all |
| a tool's source directory | 8192 entries (files and directories), 64 MiB of files, 32 levels of directories |
| a tool's build steps | 16, each an argv of 1 to 64 arguments of at most 1 KiB |
| a tool's run `argv` | 1 to 64 arguments of at most 1 KiB; an `auth` fragment 0 to 16 |
| a tool's `env` | 32 entries, each value at most 1 KiB |
| a tool's timeouts | build 1 hour (15 minutes if absent), run 15 minutes (2 minutes if absent) |
| checks of one expect | 64: each pointer of its `at`, each of its `excludes` and each of its `headers`, and one for each of `outcome`, `status`, `exit`, `captured`, `contains` and `golden` that is given |
| platform trees | 256, with 256 bundles each, and 256 MiB read by one check in all |
| entries of one platform tree | 4096, its dotfiles not counted |
| dotfiles beside families, scenarios, machines, goldens, bundles or platform trees | not counted in their limit; 4096 past it are read, and more is refused as too many |
| a platform tree file | 32 MiB, and 2 Mi YAML nodes |
| sanitizer rule files | 64 files of 256 KiB each, and 16 named by one family |
| starts one check admits | 1024 |

## `roost.yaml`

`kind: Roost`. It holds `apiVersion` and `kind` and nothing else.

## Families: `families/*.yaml`

`kind: Family`. A family is how one controller family answers, as data. It overlays one of tyto's baselines (today
`dmtf`); its `defaults` are merged over the baseline's, and each image's `profile` over the defaults. A family is
named by its file. A name that a baseline or another family has is refused.

<!-- keys profile.family -->

| Key | Holds |
|---|---|
| `baseline` | the baseline it overlays: `dmtf` |
| `defaults` | a profile (below) merged over the baseline's |
| `images` | the profiles of its BMC images, each merged over `defaults` |
| `fingerprint` | the marks that tell which controller made an answer |
| `seeds` | absolute paths a capture reads beside the common ones; at most 256 |
| `roles` | a map of role to resource path under `/redfish/v1`; at most 32. Scenarios and key rules name resources by role |
| `key` | where a capture's platform key is read from |
| `aliases` | members the alias rules read |
| `sanitizerRules` | the rule files its captures apply after `base`, in order; at most 16, none twice, never `base` |

Each entry of `images` names a BMC image by the parts the image pattern of `key` gives, and no others:

<!-- keys profile.family.images -->

| Key | Holds |
|---|---|
| `line` | the image's line |
| `channel` | its build channel |
| `version` | its version |
| `profile` | a profile merged over the family's `defaults` |

<!-- keys profile.Fingerprint -->

| Key | Holds |
|---|---|
| `controllers` | the marks of each controller's answers, by controller id; at most 16 |
| `generated` | the rule for answers the BMC makes itself rather than relays |

A mark left out is not read of that controller. Each value of a mark belongs to one controller, so that it tells them
apart. `charset` and `pragma` are set on every controller or on none: a family that sets either on some controllers
only is refused.

<!-- keys profile.Marks -->

| Key | Holds |
|---|---|
| `etag` | the hex digits of its ETag, 1 to 64; a zero is refused |
| `bare` | true: an answer with a charset and no ETag is its own |
| `charset` | whether its JSON content types carry a charset parameter |
| `pragma` | whether its answers carry a `Pragma` header |
| `nameContains` | a name token: a system whose `Name` holds it is this controller's, the relayed one; on at most one controller |

<!-- keys profile.Generated -->

| Key | Holds |
|---|---|
| `pathContains` | a path holding this text, with no ETag and a body over several lines, is the BMC's own; at most 256 bytes |

The key is read from the BMC image's name, cut into the parts of an image key by the named groups `line`, `channel` and
`version` of a pattern, and from the model and the board. A key names both `model` and `board`, or nothing at all.

<!-- keys profile.KeyRule -->

| Key | Holds |
|---|---|
| `image` | the member that names the BMC image, and the pattern that cuts it |
| `model` | the member that names the model |
| `board` | the member that names the board |
| `relays` | the image rule of each relayed controller by its id, as `image` is the BMC's; an id with marks, never `bmc` |

A source is a member of the resource a role names. A pattern matches the whole value and is at most 1 KiB. An image
pattern names the group `version`, and may name `line` and `channel`, and no other group; a model or board pattern names
no group.

<!-- keys profile.Source profile.ImageSource -->

| Key | Holds |
|---|---|
| `role` | a role of `roles` |
| `pointer` | a JSON Pointer into that resource |
| `pattern` | a regular expression the value must match whole |

<!-- keys profile.Aliases -->

| Key | Holds |
|---|---|
| `sensorNumber` | the JSON Pointer at which a sensor resource gives its number, which a legacy member names |

### What the `dmtf` baseline gives

A roost that declares nothing gets these, each `provisional`, and a run's status lists the ones it uses. A family's
`defaults` replace any of them.

- Errors: a `redfish` not-found form in the `direct` envelope; error codes and message ids under the prefix
  `Base.1.20.`, a Base registry version that holds every message tyto answers with; `GeneralError` for the answer to a
  method a resource does not allow (`errors.notAllowedMessageId`).
- Sessions: at most 4096; a 30 minute idle timeout; `401` with `WWW-Authenticate: Basic` for a request without a
  session and for a refused login; `503` when full, `400` for a malformed login, `403` when forbidden, `204` on logout;
  sessions of type `#Session.v1_9_0.Session` named `User Session`, with tokens of 32 lower-case hex digits.
- Bodies: a fresh ETag of 20 hex digits for a body a write changes. A family whose fingerprint tells controllers by
  their ETag digits gives each controller the form it fingerprints, or a fresh tag is told as no controller's.
- Writes: every write form but `precondition` and `annotated` (below).
- IPMI: every value of a profile's `ipmi` but `commandLevels`, each with the default given [below](#ipmi). The role
  `Administrator` up to `administrator`, `Operator` up to `operator`, `ReadOnly` up to `user`, and any other role without
  access.

### Profiles: `defaults` and `images[].profile`

A profile is how one controller at one image answers what its capture does not show. Every value in a family is written
as `{value: <value>, from: <source>}`, and a family whose value lacks `from` is refused. A value an image or the
defaults give replaces the value under it whole, none of its parts kept; one given without its `value`, or as `{}`, is
refused. A value is known by its place in the profile, not by its keys, so a relayed controller may be named `value` or
`from`.

<!-- keys profile.Value -->

| Key | Holds |
|---|---|
| `value` | the value |
| `from` | where it came from: `capture`, `manual`, `emulated` or `provisional`, as below; the status lists only values not from a capture |

The `from` words say who stands behind a value, and the status lists the values in use that are not `capture`:

- `capture`: tyto read it from a capture of the machine. It is the only word tyto gives a behaviour: the status never
  lists such a value.
- `manual`: the author wrote it in, from a manual or from watching a machine. tyto treats it as it treats `emulated`.
- `emulated`: the author wrote it in, as a stand-in for what a machine does. It is a label for the author; tyto gives it
  no behaviour of its own.
- `provisional`: nothing the roost holds says what the machine does, so tyto chose a default. The status lists it as a
  value to read before trusting a result.

<!-- keys profile.Profile -->

| Key | Holds |
|---|---|
| `errors` | how the BMC answers what it holds no capture for |
| `queries` | how it answers query parameters |
| `relays` | how the BMC relays each other controller's tree, by the relayed controller's id; at most 16 |
| `sessions` | how it authenticates clients and keeps their sessions |
| `listener` | what its clients can hold |
| `writes` | how it answers the writes it judges |
| `bodies` | how it writes the readings in its bodies |
| `ipmi` | how it opens IPMI sessions and refuses what it does not take |

<!-- keys profile.Errors -->

| Key | Holds |
|---|---|
| `notFound` | the form of a not-found answer: `page`, `empty` or `redfish` |
| `members` | the form of a not-found member of a collection, by the collection's type; at most 256 |
| `page` | the not-found page where the capture holds none; at most 64 KiB |
| `envelope` | how an error body is written: `wrapped` (a GeneralError around the message) or `direct` (the message's own code) |
| `code` | the prefix an error code's name follows, as `Base.1.20.` |
| `messageId` | the prefix an extended message id follows |
| `notAllowedMessageId` | the message of the answer to a method the resource does not allow, but a DELETE |
| `heads` | by form (`page`, `empty`, `redfish`), the head of an error answer in that form, as `[name, value]` pairs in order, where the capture holds no not-found answer of the form to take it from; the `redfish` one also heads the controller's other Redfish errors there, a method not allowed and a write's refusal. A `Content-Length` and a `Date` keep their places and are filled in. At most 64 headers; `Transfer-Encoding`, `ETag`, `Allow` and `Link` are refused. A form left out takes the head of the controller's own answers |

<!-- keys profile.Queries -->

| Key | Holds |
|---|---|
| `all` | a refusal that answers every query, for an image that reads none; the status then lists no other query value, its relays' included, but `perPage` |
| `allAfter` | how long the `all` answer takes |
| `expand` | how `$expand` is answered, by resource type; `""` for every type not named |
| `perPage` | members per page, by collection type; a type not named is not paged |
| `select` | the rule for `$select` |
| `topSkip` | the rule for `$top` and `$skip` |
| `only` | the rule for `only` |
| `unknown` | the refusal of a `$` parameter the family does not take, where the capture holds no answer to that path and query |
| `malformed` | the refusal of a parameter whose value cannot be read, where the capture holds no answer to that path and query |
| `range` | the refusal of a count past its rule's `most` |
| `combination` | the refusal of parameters the family takes only alone: `$expand` with `$select`, or `only` with anything |

<!-- keys profile.Rule -->

| Key | Holds |
|---|---|
| `support` | `served`, `refused` (answered with `refusal`) or `ignored` (answered as if absent) |
| `most` | for a count, the largest one served; 0 bounds nothing |
| `paths` | true: `$select` names properties within properties, `a/b`, too |
| `refusal` | the answer when the parameter is refused, or on a target it does not apply to |

<!-- keys profile.Expansion -->

| Key | Holds |
|---|---|
| `levels` | the deepest `$levels` expanded; 0 expands nothing |
| `refusal` | the answer to an expand it does not serve |
| `checked` | true: serve the expand only where every expand of the type in the capture rebuilds from its bodies |

A refusal is a fixed answer. Its status is 200 to 599.

<!-- keys profile.Refusal -->

| Key | Holds |
|---|---|
| `status` | the HTTP status |
| `form` | the body: `page`, `empty` or `redfish` |
| `messageId` | a Redfish body's message id, without its registry prefix |
| `location` | a redirect's scheme; the target is the request's host, path and query |

<!-- keys profile.Sessions -->

| Key | Holds |
|---|---|
| `cap` | the most live sessions; over 0 |
| `timeout` | how long a session may idle where the capture holds no usable `SessionTimeout`; over 0 and at most a day |
| `unauthorized` | the answer to missing, bad or expired credentials; a 4xx |
| `loginRefused` | the answer to a session create with wrong credentials |
| `full` | the answer to a session create while the table is full |
| `malformed` | the answer to a body that is not what the request needs |
| `forbidden` | the answer to a request the credentials' role may not make |
| `deleteOwnAccount` | true: a DELETE of an account that its own request is logged in as is carried out, and the account's sessions end as for any deleted account, that one's among them; by default not set, and it is refused with the `forbidden` answer. A configured account is never deleted |
| `notFound` | the answer to a session that is not live; none answers it as any path not found |
| `logout` | the answer to a logout; a 2xx |
| `session` | the session resource's type and name |
| `token` | how a session token is printed |
| `collection` | the session collection's body where the capture holds none; one JSON object |

<!-- keys profile.Answer -->

| Key | Holds |
|---|---|
| `status` | the HTTP status, 200 to 599 |
| `headers` | the head, in order: a list of `[name, value]`, the name an HTTP token and the value on one line |
| `body` | the body; at most 64 KiB |

<!-- keys profile.Named -->

| Key | Holds |
|---|---|
| `type` | the resource's `@odata.type` |
| `name` | its `Name` |

<!-- keys profile.Token -->

| Key | Holds |
|---|---|
| `alphabet` | the token's characters, distinct printable ASCII |
| `length` | its length; the token holds 96 to 256 bits |

<!-- keys profile.Listener -->

| Key | Holds |
|---|---|
| `conns` | the most open connections, over 0; the listener's default where left out. A zero or a negative cap is refused |
| `guard` | how long a socket may wait on its client, over 0; the listener's default, 10 s, where left out. A zero is refused. It is renewed for each part of an answer, but an answer that a level move or a restore waits for has one in all |

The `dmtf` baseline gives every write form but `precondition` and `annotated`, the standard Base messages, as
`provisional`, and the run's status lists them as such. A family gives a form only to differ from them, and one it gives
replaces the baseline's whole. A form is an empty body or a Base message with a status, any of the DMTF's Base registry
whose text takes no arguments or the ones the refusal has, said alike: the property for `notWritable` and `missing`, the
value and the property for `notInList`, `typeError` and `format`, the type, property and value for `exists`, and the
action for `unsupported`; the others have none. `ServiceTemporarilyUnavailable` alone is served with its wait left open.

<!-- keys profile.Writes -->

| Key | Holds |
|---|---|
| `done` | the answer to a write applied |
| `notReady` | any write while the controller is not ready |
| `lockdown` | a configuration or firmware write in lockdown |
| `notWritable` | a property outside the writable set |
| `notInList` | a value outside the property's allowable values |
| `typeError` | a value of another JSON type than the property's |
| `format` | a value longer than the controller holds |
| `malformed` | a body that is not one JSON object, a PATCH of `{}` or of annotations alone, or an action body naming none of its parameters |
| `unsupported` | an action the controller does not carry out |
| `machine` | a write the machine did not carry out |
| `exists` | a create naming what the controller already holds |
| `missing` | a create lacking a property it must set |
| `limit` | a create past the most the controller holds |
| `precondition` | a PATCH whose `If-Match` names no tag of the resource; without it `If-Match` is taken as it comes |
| `annotated` | true: a property's refusal is written under `<property>@Message.ExtendedInfo`, with no error object |

<!-- keys profile.Bodies -->

| Key | Holds |
|---|---|
| `numbers` | by surface (`sensor-reading`, `legacy`, `listed`, `report`), `as-captured`, `shortest` or `int-string`; a `report` entry captured as a string or null is written as a string once its quantity is read, keeps an exponent form it was captured in, and takes `shortest` where it held no number, unless the form is `int-string`; a signal fixed in exponent form is then its own text, trailing zeros too |
| `etag` | how a body whose readings changed is tagged |
| `unreadNull` | true: a reading the controller cannot read is written null, outside metric reports |
| `report` | how a metric report entry's value is written beyond its number form |
| `invalid` | by surface (`sensor-reading`, `legacy`, `listed`), how a reading the controller cannot read is written; a surface left out writes it as `unreadNull` says, and so does one given an empty form, `{}`, which sets aside a form the defaults gave. The metric reports' entries have forms of their own |

<!-- keys profile.Invalid -->

| Key | Holds |
|---|---|
| `reading` | `null`, `omitted` (the member left out) or `last` (as the machine last read it); as `unreadNull` says where left out |
| `state` | the word the `Status/State` beside the reading is written as; as the capture shows where left out |
| `health` | the word the `Status/Health` beside the reading is written as; as the capture shows where left out |
| `resource` | `kept`, `dropped` or `unlisted`: whether what holds the reading stays listed. Dropped, a sensor whose reading is a resource's own leaves every array that links it, a collection's members included, on every page of a collection captured in pages, and is not found at its own path, in the family's not-found form; a member holding a reading leaves its array, each count beside them lessened, and the members after it keep the `@odata.id` fragments they were captured with, so a fragment naming the member left out no longer resolves. Each is listed and found again once its reading can be read. Unlisted is dropped with the sensor still answering at its own path, which is provisional: no capture shows a controller doing it. Kept where left out |

<!-- keys profile.ETag -->

| Key | Holds |
|---|---|
| `kept` | true: the tag stays the one first served |
| `digits` | how many hex digits of the body's digest a fresh tag has; none drops the tag |
| `upper` | true: the digits are upper case |
| `withoutDateTime` | true: the body's `DateTime` is left out of the digest |
| `seeded` | true: a fresh tag is the HMAC-SHA256 of the path and the body under the controller's seed, which the run's seed gives each controller and each life of it, in place of the body's digest; needs `digits`, 1 to 64, and refuses `kept` |
| `inBody` | `header`: a body that repeats its tag as `@odata.etag` repeats the tag its head gives, character for character, wherever it is served, and leaves it out where the head carries none; a body captured without one never gains one, but the account collection's where none is captured. Left out, a body repeats a fresh tag only where it repeated the captured one |

<!-- keys profile.EntryForms -->

Unstated, each form keeps what the capture shows: a boolean keeps its captured spelling, an entry whose quantity
cannot be read keeps its captured value, and no mark is written.

| Key | Holds |
|---|---|
| `bools` | `as-captured`, `words` (`"true"`, `"false"`) or `digits` (`"1"`, `"0"`), for an entry captured as a string |
| `invalid` | the value, printable and at most 64 bytes, of an entry captured as a string whose quantity the controller cannot read |
| `stale` | a pointer within an entry, other than `/MetricValue`, to a mark written true while its quantity cannot be read and false while it can, where the entry was captured holding it as a JSON `true` or `false` |

<!-- keys profile.Relay -->

| Key | Holds |
|---|---|
| `skew` | how far the relayed `Date` runs behind the BMC's own |
| `errors` | the relayed controller's errors |
| `queries` | the relayed controller's queries |
| `bodies` | the relayed controller's bodies |
| `notReady` | the body the BMC answers the relayed paths with while the relay is shut, with a 503 |
| `notReadyMatch` | how a captured answer is told to be the not-ready one: `message-id` (the default) or `status` |

#### `ipmi`

How a controller answers IPMI over LAN, where its set says that it serves it (see [IPMI](#ipmi-1)). Where the set does,
the status lists the keys as it lists a profile's other values, the defaults as `provisional`.

```yaml
# families/<family>.yaml
defaults:
  ipmi:
    cipherSuites: {value: [{id: 17}, {id: 3, limit: operator}], from: manual}
    suiteLimits: {value: true, from: manual}
    sessions:
      cap: {value: 4, from: manual}
    roles:
      ReadOnly: {value: none, from: manual}
```

```yaml
# platforms/<platform>/controllers/<controller>/<level>.yaml
ipmi:
  channel: {number: 8, limit: operator}
```

tyto serves RMCP+ sessions, IPMI v2.0's, and no IPMI 1.5 ones. A level is `callback`, `user`, `operator`, `administrator` or
`oem`, the lowest first. A whole number, here and in a set's `ipmi`, is decimal digits with no leading zero, or `0x` and
hexadecimal digits, as `0x3d`, after a `-` where it is below zero. Any other form is refused: `010` is 8 to YAML. The numbers of a set's [`event-log`](capabilities.md#event-log) and of its `surface-life.ipmi` are held to the same two forms. A list
given empty is refused, and so is an item given twice and a null within a value. A null takes away a role, `roles` whole,
`commandLevels`, `unservedBootOptions` or `oem`, and is refused in place of any other value, which IPMI needs. A refusal by
these rules or those below names the file and the place in it, `/defaults/ipmi/...` or `/images/<n>/profile/ipmi/...`, but
not the role where a role is at fault; a value of the wrong type and a key there is not are refused with no place named. Each
default is written below as the status lists it.

<!-- keys profile.IPMI -->

| Key | Holds |
|---|---|
| `authentication` | what the controller reports of how its users may log in; by default `no IPMI 1.5 type; login other-names` |
| `cipherSuites` | the cipher suites offered, in order, each with the highest level that it is said to be for; by default `3, 17`, neither with one |
| `sessions` | the bounds on its sessions |
| `statuses` | the status code that refuses the setup of a session, by what is wrong |
| `codes` | the completion code that refuses a command, by what is wrong |
| `commandLevels` | the commands that need another level than the IPMI specification gives them; one that tyto does not serve changes nothing. See the warning below |
| `users` | whose the users of IPMI are: `joined`, the accounts of Redfish, or `split`, a table of their own. See [below](#a-user-table-of-its-own); by default `joined` |
| `roles` | by Redfish role, the highest level its accounts may have, where `split` those of the accounts file alone, or `none`; a role not named has no access. Where none has any, the status lists `no role has access`. A name is printable ASCII of 1 to 64 bytes |
| `hideUsers` | true: a login that names no user, or one that may not log in, is answered as one with a wrong password. Offering suite 0, which asks for no password, defeats it; by default `false` |
| `lockout` | whether an IPMI login counts for the lockout of its account, which it shares with Redfish unless the users are `split`: a failed one toward it, and a right one clears the count; by default `false`, where none moves the count. An account that is locked has no IPMI login either way |
| `suiteLimits` | whether a login is held to the `limit` of its suite; by default `false`: the LAN configuration tells the limits, and no login heeds them. `roost check` reports a family that states a limit and leaves this out |
| `badPasswords` | whether the LAN configuration has its parameter 26, the threshold of bad passwords, which tells the lockout where `lockout` is true and zeros elsewhere; by default `false`, the code 80h |
| `device` | what Get Device ID says the controller is; by default `id 0, revision 0, manufacturer 0, product 0, supports what is served` |
| `invalidSensor` | how a sensor without a valid reading answers Get Sensor Reading, as one of a part that is absent or has no power; by default `raw 0x00, reading unavailable, scanned` |
| `fruRead` | the most bytes of a FRU inventory device that one Read FRU Data gives, 1 to 246; by default `246`, as much as fits an answer. Under 8 it breaks a common client, which reads the 8 bytes of a device's header at once and takes what it gets for all of them |
| `selAddsDropped` | true: every Add SEL Entry, of whatever type, stores nothing and answers with the id `FFFFh`, as a controller does whose log is its own to write; by default `false`, which stores events. A record of any other type than 02h is dropped whatever this says |
| `selReadsWhole` | true: Get SEL Entry gives whole records alone, and an offset other than 0 or a count other than `FFh` has the code `CAh`; by default `false` |
| `solNotices` | true: serial over LAN tells its console when the host goes off or on and when another session ends it, and refuses what is typed while the host is off; by default `false`, which tells nothing, and acknowledges and loses what is typed to a host that is off. See [the IPMI guide](../guides/ipmi.md#serial-over-lan) |
| `version` | the pattern that finds the major and the minor of the firmware revision in the controller's version, by its groups `major` and `minor`. See [below](#the-firmware-revision-over-ipmi); by default `(?P<major>[0-9]+)\.(?P<minor>[0-9]+)` |
| `bootFlagsExpire` | whether the controller clears the valid bit of boot flags where no boot begins within 60 seconds, after a restart of the controller and after a loss of AC, as the IPMI specification has it, and lets parameter 3 of the boot options keep it; by default `false`: the flags stay until a boot takes them, and parameter 3 only reads back. See [the IPMI guide](../guides/ipmi.md#where-boot-flags-expire) |
| `unservedBootOptions` | the parameters of the system boot options, of 0, 3, 4 and 5, that the controller does not support and answers with 80h. Left out, it has them all |
| `warmReset` | what Warm Reset does: `controller-reset`, what Cold Reset does. Left out, the command is not served |
| `oem` | the rows of the OEM and group-extension commands, 1 to 128, of which tyto has none of its own. See [below](#oem-commands). Left out, each such command is answered with the code for `unserved` |

##### The firmware revision over IPMI

Get Device ID gives the active version of the firmware that the `ipmi.firmware` of the
[set](#controller-sets-controllerscontrollerlevelyaml) names. Where the set names none it is that of the one firmware that the
controller flashes and its own reset realises, so after an update it is the old version until the controller has restarted.
Where there is no such firmware, or the machine holds no version of it, the manager's `FirmwareVersion` stands in. The status
says which firmware it is.

The revision holds less than a version does: a major of 0 to 127 and a minor of 0 to 99. A major of 2000 or more gives its
last two digits, as a year, any other over 127 its low seven bits, and a minor over 99 gives 99. The pattern need not match
the whole version, unless it is anchored. A version that it finds no numbers in gives 0.00.

##### A user table of its own

With `users: {value: split, from: manual}` the table starts with the accounts that the node is started with, under the same
ids, passwords and levels, and from then on neither surface changes what the other has. An account made over Redfish has no
login over IPMI, and a user made over IPMI none over Redfish. Each table counts its own failed logins and has its own locks.
One account policy, the one that the account service shows, says for both what a password may be and when a login locks.

A user made over IPMI has a level and no role, so `roles` has no say in it.

Whose the users are is one fact of a platform, as its bundles that serve IPMI have it. Nothing says how a controller turns
one form into the other, so a tree where two of them differ is refused, by `roost check` and by a start at any of its
bundles, each bundle named with its form: `platforms/<tree> is refused: the tree's bundles that serve IPMI differ in the
ipmi.users of their family: b1 joined, b2 split`. What the family says for a bundle without IPMI counts for nothing: a
controller there carries the users along in the platform's form. A restore of a snapshot taken with the other form is refused.

<!-- keys profile.IPMIDevice -->

The value is reported whole: what it leaves out, but `support`, is reported as 0, which for a number says that it is not told. It
changes nothing of what is served.

| Key | Holds |
|---|---|
| `id` | the device id |
| `revision` | the device revision, at most 15 |
| `sdrs` | false: true says that the device gives the records of its sensors itself, by commands that tyto does not serve, and is refused |
| `support` | what the device has: `sensors`, `sdrs`, `sel`, `fru`, `ipmb-receiver`, `ipmb-generator`, `bridge` and `chassis`; `[]` for nothing. Left out, what is served: `sensors` and `chassis`, `sdrs` where the set has [records](#sensor-data-records), `sel` where it has an [event log](#the-system-event-log), and `fru` where it has [FRU inventory devices](#fru-inventory-devices). `sel` is never claimed where the set has none, stated here or not |
| `manufacturer` | the maker's IANA enterprise number, of at most 20 bits |
| `product` | the product id, at most 65535 |
| `auxiliary` | four bytes that follow the rest, as the device orders them; none are sent where it is left out |

<!-- keys profile.IPMIInvalidSensor -->

The value is taken whole: what it leaves out is 0 or false. `code` has no other key beside it. Whatever the form, no threshold
is reported as crossed and no state as asserted.

| Key | Holds |
|---|---|
| `code` | the completion code that refuses the command, such as `0xcb` |
| `raw` | the raw value given |
| `unavailable` | true: the bit that says that the reading is unavailable is set |
| `scanning` | true: the bit that says that the sensor is scanned is set |

<!-- keys profile.IPMIAuthentication -->

The value is reported whole: what it leaves out is reported as not there. It changes nothing of who may log in.

| Key | Holds |
|---|---|
| `authTypes` | the IPMI 1.5 authentication types: `none`, `md2`, `md5`, `password` and `oem` |
| `login` | the login status: `anonymous`, `null-names` (users with no name), `other-names` (users with one), `user-level-auth-off` and `per-message-auth-off` |
| `legacySessions` | whether the controller opens IPMI 1.5 sessions. `true` is refused: tyto does not serve them. Leave it out where the BMC takes them as well as 2.0 ones, and tyto reports 2.0 only |

<!-- keys profile.CipherSuite -->

| Key | Holds |
|---|---|
| `id` | its id: 0, 1, 2, 3, 6, 7, 8, 15, 16 or 17, the suites tyto serves. Any other is refused. 0, 1, 6 and 15 have no integrity, so whoever knows a session's id can send in it |
| `limit` | the highest level it is said to be for, to which a login is held where `suiteLimits` is true. Left out, it is told as `administrator` and holds no login. A client of IPMI may [set](../guides/ipmi.md#the-levels-of-the-cipher-suites) the levels, which then are in place of it |

<!-- keys profile.IPMISessions -->

| Key | Holds |
|---|---|
| `cap` | the most sessions open at once, 1 to 63; by default `15` |
| `timeout` | how long a session may idle, over 0 and at most a day; by default `1m0s` |

A status and a code are a byte, and not 0, which says that all is well, unless the table says so.
The defaults are the IPMI specification's.

<!-- keys profile.IPMIStatuses -->

| Key | Holds |
|---|---|
| `noSuite` | no offered suite is proposed, or, where `suiteLimits` is true, none at the level asked for; by default `0x11` |
| `noResources` | every session is taken; by default `0x01` |
| `noSuchLevel` | an Open Session Request for a level there is not; by default `0x09` |
| `unknownUser` | a name of no user; by default `0x0d` |
| `disabled` | a user disabled or locked out; by default `0x0d` |
| `nameLength` | a user name too long, or padded; by default `0x0c` |
| `levelRefused` | a RAKP Message 1 for a level there is not, or of a user with no access; by default `0x0a` |
| `integrity` | the client does not hold the password; by default `0x0f` |

<!-- keys profile.IPMICodes -->

| Key | Holds |
|---|---|
| `unserved` | a command the controller does not serve; by default `0xc1` |
| `level` | a session at too low a level, or none; by default `0xd4` |
| `length` | a request of the wrong length; by default `0xc7` |
| `field` | a request with an invalid field; by default `0xcc` |
| `busy` | a write of the channel's access, a chassis control, an identify or a reset of the controller while an update locks such writes, which a write of an account does not wait for; by default `0xc0` |
| `state` | a write that the present state refuses: in lockdown one of an account or of the channel and a reset of the controller, a chassis control that the machine refuses, a power cycle of a system that is off, a Set of the LAN address, its mask or its gateway while DHCP gives the address, or a write that the account cannot take, as another role for one that the node was started with; by default `0xd5` |
| `range` | a user id of 0, or past the last; by default `0xc9` |
| `absent` | a password, or access, for a user id that has no user; by default `0xcb` |
| `samePassword` | a password set that the user has already; by default `0x00`, which says that it was set |
| `noDevice` | a FRU inventory device that is not there, or whose part is absent; by default `0xcb` |
| `full` | a record added to an event log that is full and stops; by default `0xc4` |

<!-- keys profile.CommandLevel -->

Each key is required.

| Key | Holds |
|---|---|
| `netFn` | the network function of the request: even, at most `0x3e`, and neither `0x2c` nor `0x2e`, whose commands are named by the body of the request too |
| `command` | the command's number. The two that a client asks before it has a session, `0x38` and `0x54` of function `0x06`, are refused |
| `level` | the level a session needs for it |

Stating a level below administrator for `0x43`, `0x45` or `0x47` of function `0x06` hands the account table over to
every user of that level: Set User Access gives any of them the administrator's role, and Set User Password sets any
password, an administrator's included. A test of a password, which `0x47` makes too, counts towards no lockout and is not
slowed down, so a user of that level can also guess at the passwords of others.

##### OEM commands

A vendor's commands, and those of a standards body under function `0x2c`, are rows of the family. A row says which
requests it takes, what it answers, and what it does. tyto has no such command of its own.

```yaml
oem:
  from: manual
  value:
    # The same bytes always.
    - {netFn: 0x32, command: 0x10, level: user, length: 0, answer: [{value: "0a01"}]}
    # Whether a card is there, its temperature, its serial number and the major and minor of a version.
    - netFn: 0x2e
      group: 0x0a0b0c
      command: 0x01
      level: user
      answer:
        - {source: "c:card1", words: {present: 1, absent: 0}}
        - {source: "q:card1.temp0", integer: 2}
        - {source: "q:card1.serial", text: 16}
        - {source: "/redfish/v1/Managers/1#/FirmwareVersion", version: device}
    # A reset of the host, refused with 80h while it is off.
    - {netFn: 0x2e, group: 0x0a0b0c, command: 0x02, level: operator, startsWith: "01", act: host-reset,
      guard: {host: "on", code: 0x80}}
    # A text that is read by 00h, and set by 01h with 16 bytes after it.
    - {netFn: 0x32, command: 0x11, level: user, length: 1, startsWith: "00",
      answer: [{source: "/redfish/v1/Managers/1#/ServiceIdentification", text: 16}]}
    - {netFn: 0x32, command: 0x11, level: operator, startsWith: "01",
      write: {at: "/redfish/v1/Managers/1#/ServiceIdentification", text: 16}}
```

A row takes its requests at any logical unit. The first row that takes a request answers it, so a narrower row goes
before a wider one. A request that no row takes is answered with the family's code for `unserved`, whatever the
command's other rows take; a last row without `length` and `startsWith` gives such a request a code of its own. A row
that no request could get to, as one before it takes them all, is refused. A command that tyto serves cannot have a
row, nor one under any function below `0x2c`.

Every answer under `0x2c` and `0x2e` begins with the group that the request names, one that no row takes too. A
request too short to name one is answered with the family's code for `length`.

<!-- keys profile.OEMCommand -->

| Key | Holds |
|---|---|
| `netFn` | the network function of the request: `0x2c`, `0x2e`, or an even one from `0x30` to `0x3e`. Required |
| `group` | whose the command is: under `0x2c` the code of the defining body, one byte, and under `0x2e` the manufacturer's number, of three bytes, which a request has lowest byte first. Required there, and refused elsewhere. `0x52`, whose commands give out credentials for Redfish, is refused: they are never served over LAN |
| `command` | the command's number. Required |
| `level` | the level a session needs for it. Required. `commandLevels` cannot name a command that has rows |
| `length` | how many bytes the request has after its group, at most 255; left out, any number. Refused beside `write`, which has that of `startsWith` and the value |
| `startsWith` | what those bytes begin with, in hexadecimal; left out, anything |
| `code` | the completion code of the answer; left out, `0x00` |
| `answer` | the bytes of the answer, in order; left out, none. With the group at most 247 |
| `act` | what the system's computer does, in the words of a [chassis control](#ipmi-1): `on`, `off`, `shutdown`, `restart`, `nmi`, `button`, `host-reset`, `dc-cycle` or `ac-cycle`. The answer, which can have no source then, is given once it is done |
| `guard` | the state the host must be in for `act`; left out, the machine alone judges |
| `write` | a setting that the request gives the value of. It has no `act` beside it, and no source in the answer |

<!-- keys profile.OEMField -->

A part of an answer is a `value`, or a `source` with one of the forms `text`, `integer`, `version` and `words`.

| Key | Holds |
|---|---|
| `value` | bytes that never change, in hexadecimal |
| `source` | a key of the machine or a part's presence, as the source of a sensor's [reading](#sensor-data-records) is, or a place, `<path>#<pointer>`, in the controller's tree that holds a text, a number or a boolean. The path has no slash at its end |
| `text` | a text in so many bytes, 1 to 247, cut to them after a whole character or filled with zeros. A key reads as Redfish has it: `host.power` as `On`, `Off`, `PoweringOn` or `PoweringOff` |
| `integer` | a number in so many bytes, 1, 2 or 4, the lowest first, rounded to a whole one, so a place captured as `0.2` or `1.5e-254` says 0 |
| `bigEndian` | true: the highest byte of an `integer` first |
| `version` | `device`: the major and the minor of a version, two bytes, as [Get Device ID](#the-firmware-revision-over-ipmi) has them |
| `words` | a byte by each text that the source may have: for a place what Redfish shows, as `On` or `true`, and for a key the machine's own words. A part is `present` or `absent` and `host.power` is `on`, `off`, `powering-on` or `powering-off`: where a key has such a closed list of states, `words` must name them all |

A field answers with zeros in all its bytes where its source has no value now, or one that the form cannot say: a
reading that the controller cannot obtain, a number below zero or too large, a text that `words` does not name or that
holds a zero byte, a version that the family's pattern does not find, or a place that a PATCH has emptied or whose
resource is gone. What the machine starts with at the level and what its capture holds must fit the form, and are
refused if they do not.

A place is refused where Redfish does not show the capture's value with what was set since: in an account, a session,
the entries of a log that the set models, a Task or a subscription, in the collection of any of these, and an entity
tag. One under a system's `Boot` is refused too.

<!-- keys profile.OEMWrite -->

| Key | Holds |
|---|---|
| `at` | the place, `<path>#<pointer>`, whose value a PATCH may write, as that of a settable [LAN parameter](#ipmi-1). It is refused where a source is: a row sets neither a boot option nor a password |
| `text`, `integer`, `bigEndian`, `words` | how the bytes after `startsWith` say the value, as in an answer. The value is of the kind that the capture holds there. No two `words` may share a byte |
| `version` | refused: two bytes do not give a version back |

<!-- keys profile.OEMGuard -->

| Key | Holds |
|---|---|
| `host` | `on` or `off`, as Get Chassis Status tells of the host |
| `code` | the completion code that refuses the act in the other state, not 0 |

A key or a part that the hardware does not have, an act there is not, and a place that the capture has nothing fitting
at are refused by `tyto roost check` and by a start alike, at each level that serves IPMI: `families/<family>.yaml:
/ipmi/oem/value/<n>/...`, counted from 0. So a family's rows must hold for every machine of it that serves IPMI; rows
for some alone go in the `profile` of their images.

## Sanitizer rule files: `sanitizer/*.yaml`

`kind: SanitizerRules`. A rule file names properties the sanitizer must replace, and parts of a string it must collect,
beyond tyto's own `base` file. A file from a roost may only replace and collect, so it can only make sanitizing
stricter. A family names the files its captures apply in
`sanitizerRules`; a capture applies `base` first, then those, in order.

A name holds lower-case letters, digits, `-` and `_`, 1 to 64 of them, and does not start with `-` or `_`. Dotfiles are
skipped and do not count toward the 64 files.

<!-- keys rules.RoostFile -->

| Key | Holds |
|---|---|
| `revision` | the file's revision, 1 or more |
| `properties` | its rules |
| `parts` | its parts: names found inside a string; at most 64 |
| `credentialHeaders` | header names that carry credentials; letters, digits, `-` and `_`, at most 64 |

<!-- keys rules.RoostRule -->

| Key | Holds |
|---|---|
| `property` | the property name, matched without regard to case; printable ASCII, at most 128 bytes |
| `type` | the resource type the rule is limited to; letters and digits, at most 64 |
| `suffix` | true: the rule matches every property whose name ends with `property`, without regard to case |
| `action` | `replace`, the one action a roost's file may take |
| `class` | the class of the values: `account`, `cert`, `ip`, `mac`, `name`, `secret`, `serial`, `session` or `uuid` |
| `domain` | true: a `name` value is a domain name whole |
| `image` | true: a `name` value is an image's name or path, drawn in its own shape with its file extension kept |

<!-- keys rules.RoostPart -->

| Key | Holds |
|---|---|
| `type` | the resource type the part is limited to, exactly as the body names it; letters and digits, at most 64 |
| `property` | the member the part is limited to, matched without regard to case; none: every member of the type |
| `pattern` | a regular expression of exactly one capture group, at most 512 bytes and compiling to at most 2000 instructions; Go's syntax, which has no backtracking |

A part finds, in each string of a resource of its `type` (and its `property`, where it names one), what the group
holds in every match of the pattern, and collects each as a `name` drawn in its own shape: letter for letter and digit
for digit. A group that holds no byte collects nothing. `base` holds two: a system model's configuration suffix, and
the build token in a firmware image's name.

Matches do not overlap. A pattern that consumes the byte before or after its token, as a boundary class does, can miss a
second token that shares that byte with the first: two tokens joined by one separator find the first only.
`type` is matched exactly, so `computersystem` is not `ComputerSystem`; `property` is matched without regard to case.

A part scans a whole string and collects every match of its pattern in it. The pattern's 2000-instruction bound at load
bounds the cost per byte; the run's own limits on collected values bound how many it keeps.

`roost check` reads every rule file with `base` alone, then each family's list together with `base`. It refuses:

- an action other than `replace`, a class outside the list, or an option its class does not take (`domain` and `image`
  take `name` only);
- a part with no type, or a type or property that is no name, or a pattern that is no expression of exactly one capture
  group or is over 512 bytes or 2000 instructions, or more than 64 parts;
- a rule an earlier file other than `base` makes dead: one for a property it already rules otherwise;
- two rules of one property, type and suffix in a file that differ;
- a family that names a file neither the roost nor tyto holds, `base`, or one file twice.

A part that repeats one of `base` (the same type, property and pattern) is reported alike. A rule for a property
`base` already rules otherwise is no refusal: `base` applies and the rule never takes effect, so a `base` that comes
to cover a roost's rule breaks no roost. The check reports the file on standard output, as `sanitizer/<name>.yaml
holds a rule that base also gives`, and exits 0 if nothing else fails.

## Platform trees: `platforms/<tree>/`

A platform tree describes one machine as tyto models it: its controllers, their firmware levels, the hardware behind
them and the controller sets that say how each controller answers at each level. A tree holds only authored files; a
capture lives in a roost machine or in the roost's sanitized captures, which a set names.

### `topology.yaml`

`kind: Topology`.

<!-- keys platform.Topology -->

| Key | Holds |
|---|---|
| `controllers` | each controller, by its id |
| `joins` | how one controller reaches another |

<!-- keys platform.Controller -->

| Key | Holds |
|---|---|
| `family` | its family, which names a family file; given for a controller exposed on a network, refused for one seen only through a join |
| `exposed` | the networks it is exposed on: the word `oob`; none for a controller seen only through a join |
| `levels` | its firmware levels, oldest first, none twice |

<!-- keys platform.Join -->

| Key | Holds |
|---|---|
| `from` | the exposed controller that relays |
| `to` | the unexposed controller behind it |
| `mode` | `redirect`, the one mode: `from` redirects a path to `to` |
| `readiness` | when `to` answers: `host-boot-complete` (once the host has booted) or `always` |

A topology is refused for:

- a controller with no levels, or a level that is no id or is given twice;
- a controller exposed on a network with no family, or one seen only through a join that names a family;
- a controller exposed nowhere and joined by none;
- an unknown mode or readiness;
- a join between controllers that are not two of its own;
- a controller joined more than once;
- a join that is not from an exposed controller to an unexposed one.

### `bundles/*.yaml`

`kind: Bundle`. A bundle is one combination of firmware: a level for every controller of the topology, and a version
for each component firmware. A tree has at least one bundle; `roost check` loads the tree once for each.

<!-- keys platform.Bundle -->

| Key | Holds |
|---|---|
| `controllers` | a level for each controller, one the topology lists |
| `components` | a version for each firmware, keyed `<kind>[/<class>].<firmware>` |

A node follows its machine's firmware: when a firmware slot becomes active, the node moves itself to the one bundle of
its tree whose `components` are all the versions the machine's active slots hold. A bundle states only the firmware it
cares about, and one that states none matches nothing. Where no bundle or several match, the node stays and its status
lists an `unvalidated` row naming the versions. A tree whose bundles state no version is not matched against. The
operator's `level` act leaves the active slots holding the versions the bundle it moves to states.

### `firmware-steps.yaml`

`kind: FirmwareSteps`. Optional. Which bundle the `level` act may move a node to from which, and which firmware updates
a controller takes, so that a platform whose firmware only goes forward, or only by one step, says so. With no file every
bundle may follow every other and every update is taken. The file is read within the tree's limits. A tree with one
offers the need `firmware-steps`.

<!-- keys platform.Steps -->

| Key | Holds |
|---|---|
| `next` | for every bundle of the tree, once, the bundles a move from it may take the node to; `[]` for none |
| `refusal` | the name of a refusal the controller sets state in their `firmware-update` `refusals`: how a client sees an update the steps do not allow; given when any set of any bundle takes updates, and then every such set states it, and given only then |

Moving to the bundle the node is at is always allowed and is not written. A list names bundles of the tree, none twice
and never its own. The node's start is not judged, nor is `restore` or an act on the machine. `roost check` refuses a
bundle of the tree that is no key, a key or a listed name that is no bundle of the tree, a name repeated or listed in
its own list, a list or a name written null, and an unknown key. It does not judge a scenario's `level` steps against
the graph: one the graph does not allow answers 409 when the scenario runs, and the scenario's `expect` says whether
that was meant. A refusal written null or empty, one that is no name, one a set that takes updates does not state, none
where a set takes them, and one where no set of the tree does are refused too.

A controller judges a firmware update once its image has been read, before any slot is written, after an armed refusal and
after the refusals the image's own digest gives. It judges from the bundle whose versions the active slots hold, where one
bundle alone does, and from the bundle the node serves otherwise: a machine that has just taken another bundle's versions
is judged from there before the node has self-levelled to it. The update is taken when the versions the machine would hold
once everything staged is active, with the image's, are those of that bundle or of a bundle in its `next`. Otherwise it
judges only what would change, so that a firmware off every bundle that the update leaves alone blocks nothing, and
re-flashing what is running is always taken: each firmware that would change must take the version of that bundle or of
one bundle in its `next`, the same one for all, wherever either of the two states one. Otherwise it is refused in the form
`refusal` names, and the run `updates` lists says `"by": "steps"`. tyto never orders version text, so a downgrade is an
update that leaves a bundle the graph does not allow from here. A firmware neither bundle of the pair states is not held
to anything, and an image that sets no version is not judged. What is staged counts, an image being applied or pending:
a pending slot survives a `level` move, which writes only the active slots, and counts toward every later judgement until
a reset realises it.

### `hardware.yaml`

`kind: Hardware`. The machine behind the controllers. Its names (computers, components, kinds, classes, firmware,
regions, constraints) are plain names, and none is `node`.

<!-- keys platform.Hardware -->

| Key | Holds |
|---|---|
| `sku` | the machine's SKU |
| `computers` | each computer, by id |
| `components` | each part, by id; a computer and a component never share an id |
| `power` | the power graph |
| `signals` | the signal graph, by `<owner>.<signal>`, the owner a computer or component |
| `counters` | the counter reset table, by row name: which counters reset on which events; a counter no row holds never resets |
| `links` | each part with a link, by component id: the width it trains at seated well |
| `faults` | how the machine's faults end on this platform; each fault on its default where left out |
| `wiring` | what each controller of the topology can reach, by controller id; every controller is named |
| `firmwareRules` | which reset realises a pending image of each firmware, by `<kind>[/<class>].<firmware>` |
| `statechart` | the statechart of each computer or component, by id |
| `hosts` | how each computer's host boots and stops, by computer id |

A computer has no keys of its own: write `host: {}`.

<!-- keys platform.Component -->

| Key | Holds |
|---|---|
| `kind` | its kind, as `cpu`, `psu` or `bmc` |
| `class` | sets it apart from others of its kind that carry their own firmware line |
| `board` | the component that carries it, whose seating its own follows |
| `firmware` | its firmware kinds; each needs a firmware rule |

<!-- keys platform.Power -->

| Key | Holds |
|---|---|
| `sources` | the feeds, by id |
| `graph` | which components each feed powers |
| `constraints` | rules on requests to the hardware, by id |

<!-- keys platform.PowerSource -->

| Key | Holds |
|---|---|
| `external` | true: a port the node does not control |

<!-- keys platform.Constraint -->

| Key | Holds |
|---|---|
| `when` | `has(<component>)`; always where left out. An empty string is refused |
| `require` | `count(<kind>, healthy) >= <n>` |
| `for` | the request it gates: `power-on`, `power-off`, `host-reset`, `dc-cycle` or `ac-cycle` |

A signal's `from` is an expression: a number, another signal's id, `sum(a, b, ...)`, `noise(x, a)` (x plus a draw in
`[-a, a]`), or `on(<region>, a, b)` (a while the region, as `host.power`, is on, else b). A whole `from` may instead be
`counter(rate)`: a count that adds its rate, where above zero, at each tick while its part can be read, from what it
last read, and stops at the most it can be written as: 2^63-1 for a whole rate counting from a whole number, else the
range and decimals of any other value. A whole rate is rounded as any value is written. A count read from a capture it
cannot count from, such as one past 2^63-1 or written with an exponent, reads as it was captured and counts no further.
A counter is never noised, a sum over one is refused, and a signal reading a count past that range, or one it does not
count, reads nothing.

A whole `from` may also be a number in exponent form, such as `1.5e-254`, for a reading past what any other signal
holds, such as a very small error rate. The signal always reads that text as it is written, and a place captured in
exponent form is served in the form it has, so one whose capture holds the same text gives it back byte for byte, but
for trailing zeros that `shortest` drops. A place captured as a plain number shows it rounded to its own decimals, as it
does any signal: `1.5e-254` at one captured `24.5` is `0.0`, and `7.5e+300` there has 301 digits before the point. One
that gives no decimals, as a null, a report entry that held no number, or a plain number written `shortest`, shows the
signal's own text, and one written `int-string` shows it rounded to a whole number. The number has one digit before the
point, not 0, and at most 16 after it, then `e` or `E`, a sign or none, and an exponent of 1 to 3 digits from -400 to
400, with no minus on one of 0. No other signal may read it, it is no term of an expression, and it takes no offset; it
can be held, at a number or at one in this form, which no other signal can, and frozen. No sensor of IPMI, and no
`integer` of an OEM answer, may have it as its source, as its raw value would be 0 or the last one. `roost check`
refuses a file that breaks these rules, and the operator's act is refused 400.

A signal may take its value from outside the machine, as what a power shelf puts out is decided by every load on its bus:
`shelf.output: {from: 2500, input: true}`. It reads its `from`, a plain number of at most 9 digits before the point and 6
after it, until the operator gives it a value with [`machine-input`](../guides/operator.md#give-a-signal-a-value-from-outside),
and then that value, written in the finer of the decimals of the two, so that nothing given is rounded away. Other signals
read it by its id, as in `sum(shelf.output, 50)`, each written in its own decimals. The machine holds the value at
`i:<signal>` once one is given. `roost check` refuses an `input` whose `from` is any other expression.

A signal is written with as many decimals as the finest number in its expression, or in a signal it reads, at most 6;
a counter, with its rate's, or those of the value it last read where they are finer. The value is rounded half away
from zero to them, and one whose digits written are all zero has no sign: never `-0`.

<!-- keys platform.Signal -->

| Key | Holds |
|---|---|
| `from` | the expression |
| `input` | true: the signal's value comes from outside the machine. `from` is then a plain number, not one in exponent form, which the signal reads until it is given a value; by default `false` |

A row of the counter table resets its counters when a counter's part goes through an event it names: an event as the
part's chart takes it (`power-off`, or `perst` where a chart turns a reset into one), or, for a part with no chart, as
the chart of the nearest board carrying it takes it; a computer's own requests and resets, as `power-on`, `power-off`,
`host-reset`, `dc-cycle` or `ac-cycle`, a cycle that brings it back on also a `power-on`; a loss of AC, which every part goes
through whatever its chart, as `ac-loss`, `power-off` and, where its chart takes one, `perst`; an AC cycle, a loss of AC
and its return (`ac-restore`, `ac-cycle`); `reseat`, which the part reseated goes through; or `controller-reset`, which
the parts a controller flashes go through when it resets. A row naming an event a part it holds never goes through is
refused. A counter living in a controller also resets each time that controller boots: after its reset, or when AC
returns. A reset counter reads zero, and counts on from there; a held counter stays at its hold.

<!-- keys platform.CounterRow -->

| Key | Holds |
|---|---|
| `signals` | patterns of the counter signals the row holds, each matching one; a signal is held by one row at most |
| `lives` | `machine`, or the id of the controller of the topology it lives in; `machine` is refused where a controller has that id |
| `resetOn` | the events that reset its counters, each named once: one of `ac-loss`, `ac-restore`, `standby`, `power-on`, `power-off`, `perst`, `host-reset`, `dc-cycle`, `ac-cycle`, `controller-reset` or `reseat` |

A part's link is set to train at its width, held at `<part>.link-set`; the operator, or a layer driving the bus, may set
it narrower, `0` for a link down, and a reseat sets it to its width again. What the link shows, held at
`<part>.link-width`, is the width set, capped by the faults standing on the part: `0` while the part, or a board carrying
it at any depth, is out; at most its width seated badly while the part, or such a board, sits badly. A fault never widens
a link, a width set never hides a fault, and once the fault ends the width set shows again. A start may give either; one
it leaves out it takes from the other, or from the width. A reseat without power seats the part well; with power it
leaves it as `poweredReseat` says. A board taken out takes out every part it carries, and one put back or reseated
brings back those that went out with it, not one taken out on its own; a reseat or a replace of a board is a reseat of
each part it carries. A part put back, reseated or replaced on a board that is out goes back on it, without power, and
stays out until the board comes back with it. A part out takes no width and no misseat. A board's carrying may not loop.

<!-- keys platform.Link -->

| Key | Holds |
|---|---|
| `width` | the lanes it trains at seated well, 1 to 64 |
| `misseated` | the most lanes it trains at sitting badly, below its width; half its width, rounded down, where left out, so a one-lane link goes down |

A part's condition is held at `<part>.health`, `ok`, `warning` or `critical`, and the worst health a condition gave it
since it last cleared at `<part>.health-kept`; a stated row shows either, as `OK`, `Warning` or `Critical`. A part whose
condition is critical is not healthy to a power constraint. A replace ends both, and with them every other fault on the
part: a misseat, a width set, and a hold, a freeze or an offset of its signals.

An event reaches a part as the counter table's events do, and a part with no chart of its own goes through those its
nearest board's chart takes, so a card on a riser is power cycled with the riser. A part with no chart on no charted
board goes through only the node's events, `reseat` and `controller-reset`. An event named in `conditionClearedOn` or
`keptClearedOn` must reach every part the machine's start gives a health, or, where the start gives none, some part; one
that cannot is refused.

<!-- keys platform.Faults -->

| Key | Holds |
|---|---|
| `poweredReseat` | what a reseat of a part with power leaves: `clear` (seated well, the default), `misseat` (sitting badly, where a misseat shows: the part or one it carries has a link) or `unchanged` (seated as it was); a replace seats the new part well whatever this says. A part has power where its power region is on, else where that of the nearest board carrying it that has one is, else where a computer is on |
| `conditionClearedOn` | the events that end a part's condition as they reach the part, each named once, from the events `resetOn` takes; none where left out |
| `keptClearedOn` | the events that return a part's kept health to its health as they reach the part, after any condition they end; none where left out |

<!-- keys platform.Wiring -->

| Key | Holds |
|---|---|
| `sensors` | patterns `<component>.<signal>` of the sensors it reads, each matching a component |
| `power` | the computer it powers |
| `flash` | component patterns it flashes and reports the slots of; one component is flashed by one controller |
| `boot` | how long it boots after its reset or the return of AC, over zero and at most a day; 30s where left out |

<!-- keys platform.FirmwareRule -->

| Key | Holds |
|---|---|
| `realisedBy` | `none`, `host-reset`, `dc-cycle`, `ac-cycle` or `controller-reset` |
| `applyFor` | how long a flash of this firmware takes where the update runs in phases, at most an hour; the update's own apply time where left out |
| `interrupted` | what a cut or reset that ends a flash leaves: `fallback` (the other image, the default), `recovery` (the part reads `recovery` as its version) or `dark` (the part answers nothing until it is replaced, so its serial must be bound) |
| `recovery` | the version a part reads in recovery; stated exactly when `interrupted` is `recovery` |

A chart's parents run from the node to a computer to a component, with no cycle. A parent event it does not list, it
ignores.

<!-- keys platform.Chart -->

| Key | Holds |
|---|---|
| `parent` | the computer or component above it; the node where left out, and always the node for a computer. An empty string is refused |
| `regions` | its regions: `power`, `boot-progress`, `firmware-activation` |
| `parentEvents` | what it does with each parent event: `propagate` it, or turn it into the event named; a part holding a controller's own image is on standby power, so no event of a computer may reach it, through the parts above it, as `ac-loss`, `ac-cycle`, `power-off`, `standby` or `dc-cycle` |
| `guards` | a guard on each event: `mirror(<key>) == <value>` or `!=` |

<!-- keys platform.Host -->

| Key | Holds |
|---|---|
| `post` | its POST states in order, each held for its time |
| `complete` | the state that completes the boot; `SystemHardwareInitializationComplete` where left out. An empty string is refused |
| `noBoot` | the state a POST that finds nothing to boot ends at, in place of `complete`; none where left out |
| `consolePort` | the host's serial port that its console is on, the one wired to the controller, `ttyS0` or `ttyS1`; `ttyS0` where left out. An empty string is refused. It changes nothing of a simulated host; a host in a virtual machine has its console on that port |
| `settings` | the firmware of a part that holds the host's settings, below; none where left out |
| `shutdownTime` | how long its OS takes to honour a graceful request, over zero and at most a day; 1s where left out |
| `powerTime` | how long the computer takes to power on or off, over zero and at most a day; 2s where left out |

<!-- keys platform.HostSettings -->

| Key | Holds |
|---|---|
| `part` | a component with firmware |
| `firmware` | one of the part's firmware: a change of the image active in it, and no other of the part's, empties the settings staged for the host |
| `kept` | `true` where the staged settings outlive that change; they are emptied where left out |

An emptying is listed in run validity as a `settings-emptied` divergence, naming the host and the part. The record is
machine state: a restore carries the one its snapshot holds and drops one it does not.

<!-- keys platform.PostStep -->

| Key | Holds |
|---|---|
| `state` | a boot progress state, named once and apart from `complete` |
| `for` | how long it is held, as `1s` |

With no `post`, a host steps through two default states a second each. Every timing is at most a day and none is below
zero, and a `shutdownTime`, `powerTime` or `boot` that is written is over zero: a zero is refused, since leaving the key
out is how the default is asked for. A POST has at most 64 states.

A hardware file is refused for a firmware with no rule, a board that is not a component, a controller the wiring does not
name, wiring for a controller the topology does not list, a wiring pattern that is not one or matches nothing, power
wired to something that is not a computer, a flash two controllers write, a power graph from an undeclared source or to
a non-component, a link of a part that is not a component or of a width out of range, a fault key naming an outcome or
event that is none, a signal of nothing the model holds, a statechart parent out of order or in a cycle, and a bundle
version for no component's firmware.

### `states.yaml`

`kind: States`. Optional. The named states a capture of the tree may show, which an operator at the chassis knows and a
capture cannot: a fan failed, a supply pulled. `entries` is a map keyed by the state's id, at most 64 of lower-case words
joined by hyphens, at most 64 characters. A tree that declares a state no capture names is refused, and so is a capture
that names one the tree does not declare.

<!-- keys platform.States -->

| Key | Holds |
|---|---|
| `entries` | the states |

<!-- keys platform.State -->

| Key | Holds |
|---|---|
| `what` | what the state is |

### `images.yaml`

`kind: Images`. Optional. What the firmware images pushed to a controller with the `firmware-update` capability are, by
the SHA-256 digest of their bytes: at most 64 images. An image sets the versions of the firmware it holds, or is refused.
A digest is 64 lower-case hex digits, given once. No image is stored; the digest alone names it.

<!-- keys platform.Images -->

| Key | Holds |
|---|---|
| `images` | the images |

<!-- keys platform.ImageEntry -->

| Key | Holds |
|---|---|
| `sha256` | the digest of the image |
| `sets` | the version each firmware key the image sets, as `<kind>[/<class>].<firmware>`, each naming firmware some component has |
| `refuse` | instead of `sets`, the name of a refusal the controller sets state in their `firmware-update` `refusals`; exactly one of the two |

An operator can state an image too, with the `update-expect` act, and what it states wins over this file. The
`update-refuse` act arms one of the set's `refusals` for the next updates, whatever their image is.

A set's `firmware-update` may state a `lock`, the vendor's refusals while an update verifies or applies:
`manager-reset` refuses the controller's own Manager reset action and `writes` every other write but the update's own,
each in the `busy` form, which must answer `now`. `writes` locks only the controller's own writes, not those it relays to
another, and sessions and accounts are never locked. Without `lock` nothing is refused, as the standard has it; an empty
or null list, an item twice, an unknown item or a `lock` without `phases` is refused.
[capabilities.md](capabilities.md#firmware-update) gives the key.

### `divergences.yaml`

`kind: Divergences`. Optional. The register of the platform's stated differences from the hardware. A tree whose
register lists one offers the need `divergences`. `entries` is a map keyed by the difference's id, a name.

<!-- keys platform.Divergences -->

| Key | Holds |
|---|---|
| `entries` | the differences |

<!-- keys platform.Divergence -->

| Key | Holds |
|---|---|
| `path` | the path it is at |
| `what` | what differs |
| `from` | where the statement came from: `capture`, `manual`, `emulated` or `provisional`, as for a profile value |

### Controller sets: `controllers/<controller>/<level>.yaml`

`kind: ControllerSet`. A set is one controller's data at one firmware level, in one file. Its id is
`<controller>/<level>` and its file is `controllers/<controller>/<level>.yaml`. For each bundle, the tree selects each
controller's set at the bundle's level. A directory of a controller the topology does not list is refused.

A set takes its templates from exactly one source:

- `captures`: its own captures, 1 to 16, each by reference to a roost machine or to a sanitized capture of the roost, the
  first the primary. Only an exposed controller's set holds them.
- `capturedIn`: the set of the exposed controller that joins it, whose capture it was seen in. Only a joined
  controller's set uses it, and its level must agree with the level the capture records for it.
- `templatesFrom`: a stand-in, another set of the same controller that has templates of its own.

<!-- keys platform.ControllerSet -->

| Key | Holds |
|---|---|
| `key` | the set's key: given on a set of an exposed controller whose family has an `image` key rule, and only there |
| `captures` | the captures this set's own are, 1 to 16: each a roost machine's, or a sanitized capture of the roost; the first is the primary |
| `capturedIn` | a set id |
| `templatesFrom` | a set id |
| `capabilities` | the capabilities the set switches on, each by name with its parameters; none when left out. [capabilities.md](capabilities.md) lists each with its parameters |
| `ipmi` | says that the controller serves IPMI over LAN, and how it is set up; `{}` takes the defaults, and none when left out. Only a set of an exposed controller may state it |
| `stated` | hand-written binding rows, below; none when left out |

The key names the BMC image a capture of the set was taken from, by the parts the family's image pattern cuts: the
`line` and the `channel` where the pattern names them, and always the `version`. Only a set of an exposed controller
whose family has an `image` key rule has one, and there it is required: a set of that controller with no key is
refused, and so is a key on a set whose controller is seen only through a join or whose family has no image rule, since
nothing reads it. A start is refused unless the image its capture shows has exactly the parts the key gives.

<!-- keys platform.Key -->

| Key | Holds |
|---|---|
| `image` | the image's name, in parts |

<!-- keys platform.Image -->

| Key | Holds |
|---|---|
| `line` | the image's line, where the family's pattern names one |
| `channel` | its build channel, where the pattern names one |
| `version` | its version |

<!-- keys platform.Capture -->

| Key | Holds |
|---|---|
| `machine` | a machine of the roost whose `platform` is this tree |
| `sanitized` | the name of a sanitized capture of the roost, `captures/sanitized/<name>`; one of `machine` and this |
| `on` | the machine's switches turned on when it was captured, with `machine` alone; at most 64, none twice |
| `levels` | the level of each controller it joins, as the capture shows it; at most 64 |
| `hostPower` | `off` where a sanitized capture shows the host off; left out, the host is on. Not on a `machine` |
| `states` | the named states the capture shows, each declared in the tree's `states.yaml`; at most 8, none twice |
| `unit` | an opaque label of the unit the capture was taken from: lower-case letters, digits and hyphens, at most 32; a `capture.json` that records a unit must agree |
| `defects` | the answers the capture holds that strict JSON refuses, each a defect; at most 64, no path twice |

<!-- keys platform.Defect -->

| Key | Holds |
|---|---|
| `path` | a path a machine may hold, with one query at most, which names one answer there; no fragment |
| `breaks` | how its answers break: `duplicate-name` or `invalid-text`, as below |

`duplicate-name` is a name given twice in an object; `invalid-text` is a string with bytes that are not UTF-8, or an
escaped lone surrogate. The service root is never a defect: its links are read, so a capture whose root strict JSON
refuses is refused, declared or not.

The first capture is the primary, which a start that names no capture serves, and which the run's validity and a
scenario start use. The others are listed for a start that names one of them: it is served as that entry, at its levels
and with its defects. No two captures of a set are the same capture (the same machine with the same switches, or the
same sanitized capture), and none shows the conditions of another: its levels, host power, states as a set, and unit are
not all equal. A machine and a sanitized capture are not held to that: a machine made of a capture is listed beside it,
so that compare holds the tree to the capture and scenarios start the machine. A capture a set does not list is held to
the primary's levels. A `capture.json` that records states must record exactly the entry's `states`; one that records a
unit and an entry that names one must agree on it.

A sanitized capture shows the host off where every stated row of the platform whose source is `host.power` reads `Off` in
it, and tags hold both ways: one that shows the host off, the primary included, carries `hostPower: off`, and one that
does not, carries no `hostPower`; serve and `roost check` refuse either kind of mismatch. A tree that binds no `host.power`
shows nothing of its host's power, so none of its captures may be tagged off. A machine's power is what its file says:
`hostPower` is refused on a `machine`, and a machine's capture is not held to its power.

A sanitized capture's name is an id: at most 128 of letters, digits, dot, underscore and hyphen, so a capture named by
its label and time needs no colon. It is opened through the roost a directory at a time, and a symlink at any step, a
name that is no directory and a capture that carries the marker are refused.

A declaration covers every answer the capture holds at its path, bare or with a query, such as each page of a paged
collection: each is strict, or breaks the way declared. An answer that breaks is kept as captured and answered as it
was; no member of it is read as JSON, so nothing binds from it, a query on it answers as one on a body that is not JSON,
and a replica serves its identities as captured. An answer at another path that breaks, such as a parent's expand that
inlines a broken member, needs a declaration of its own, whose path carries that answer's query. Each declaration is
listed in the run's validity as `captured defect`, under the controller that answers its path.

A declaration that does not hold refuses the capture: a path the capture holds no answer at, answers that are all strict,
or one broken another way. So does an answer that is broken and undeclared. A stated row at a declared path refuses the
capture, since nothing binds there. A replayed directory and a capture named another way take no declarations.

`roost check` holds every listed capture to the roost, the primary and the others alike, where `serve` imports only the
one it serves: the machine exists, is of this tree and has the switches; every machine of the tree is named by some
set's capture; every state the tree declares is named by a capture; and each capture shows levels some bundle of the tree
that takes its templates from the set is at. In a tree of several exposed controllers the exposing one is the first by
id: the captures the other exposed controllers' sets list are held to the roost, but are neither held to a bundle's
levels nor admitted, since no start serves them. A `capture/` or `import/` directory among the sets is refused, as
is any other entry outside the layout: a capture lives in a roost machine or in the roost's sanitized captures.

The capabilities a set names are the ones its controller runs; each takes the parameters
[capabilities.md](capabilities.md) gives it, and one named with a null value is refused.

The stated rows are binding rows written by hand: each binds a captured value to the machine's state. A stated row wins
over a generated row at the same place. A start whose capture holds no answer of the set's controller (a dark relayed
controller) skips the rows, and its run's validity lists them as `stated rows skipped`, under that controller, so one
tree serves captures where the controller answered and ones where it was dark. Where the capture holds a resource the
rows name, answered as another controller's, the rows are not skipped and the start is refused.

<!-- keys platform.StatedRow -->

| Key | Holds |
|---|---|
| `at` | the place: `<path>#<pointer>`; each row at a place no other row takes |
| `source` | what it shows: a region or setting `<owner>.<name>` (`host.power`), a quantity `q:<signal>`, a presence `c:<part>` |
| `transform` | `floor`, or nothing |
| `form` | how it writes the value: `as-captured`, `shortest` or `int-string`; none follows the surface's number form |
| `shared` | true: its name may stand at the places of several quantities, which then share it |

#### IPMI

A set's `ipmi` holds what the controller is set up with. How it answers is its family's [`ipmi`](#ipmi). A null in it is
refused.

Each level's set states its own `ipmi`, so a controller serves IPMI at the levels whose sets say so. `templatesFrom` does
not carry it: a stand-in that serves IPMI says so itself. At a level that serves none, the port refuses what comes.

`enabledAt` names the place whose value turns IPMI over LAN off and on, such as
`/redfish/v1/Managers/1/NetworkProtocol#/IPMI/ProtocolEnabled`. The capture must hold a boolean there. A client writes it
where the set keeps it, by `stored-settings`. While it is false the controller answers no datagram, and its sessions are
over.

`limit` and the family's `authentication` are the channel's access until a client sets it. The
[IPMI guide](../guides/ipmi.md#the-channel) tells what a client changes.

The set's keys carry no `from`, as its other keys do not. Their whole numbers are written [as those of the family
are](#ipmi). Where the set states `ipmi`, the status lists the channel's number and the limit in force, each `manual` where
the set states it and `provisional` where it is the default. A limit that a client set over IPMI is listed as from `client`.

The status lists the act of each control of `control` and the firmware of `firmware` too, `manual` or `provisional` likewise,
the place that `restorePolicyAt` names, and that of `identify` with its two values.

<!-- keys platform.IPMI -->

| Key | Holds |
|---|---|
| `channel` | the LAN channel |
| `enabledAt` | the place, a path and a pointer joined by `#`, whose boolean turns IPMI over LAN on; on for good when left out |
| `firmware` | the firmware whose version Get Device ID gives, as `<kind>[/<class>].<firmware>`: one of one part that the controller flashes. Left out, it is the one that the controller's own reset realises, and where there are several the set is refused |
| `restorePolicyAt` | the place whose text Get Chassis Status gives as the power restore policy: `AlwaysOff`, `LastState` or `AlwaysOn`. Any other text, and the key left out, give it as unknown |
| `identify` | the place that Chassis Identify shows at. Left out, Get Chassis Status alone shows it, and the status lists an `ipmi-only` divergence |
| `control` | what each control of Chassis Control does to the computer that the controller powers |
| `boot` | whose the boot flags are. Left out, they are the boot override that Redfish shows |
| `sdr` | the sensor data records, in the order that they are served in; at most 1024. See [below](#sensor-data-records) |
| `fru` | the FRU inventory devices. See [below](#fru-inventory-devices) |
| `lan` | the parameters of the LAN configuration, each by its key |
| `sel` | the system event log. Left out, none is served: its commands answer as ones not served, and Get Device ID claims none. See [below](#the-system-event-log) |
| `sol` | serial over LAN, the serial console of a computer. Left out, the controller serves none. See [below](#serial-over-lan) |

The capture must hold a value at each place. A client changes one over Redfish where the set keeps it, by
`stored-settings`, and Get Chassis Status has it at once. A pin is of Redfish alone, and no IPMI command shows it.

<!-- keys platform.IPMIBoot -->

`boot` is refused in a set without the [`boot-override`](capabilities.md#boot-override) capability. A split store is refused
too where the capture leaves the controller no override that it can write. Without `boot`, such a controller answers each boot
option as one that it does not support. The status lists the store.

| Key | Holds |
|---|---|
| `store` | `joined`, the boot override of Redfish, or `split`, a store for each surface |
| `consumes` | the surface whose store a boot takes, `ipmi` or `redfish`. Required where the store is split, and refused elsewhere |

<!-- keys platform.IPMIIdentify -->

Each key is required. `lit` and `off` are two booleans or two texts of 1 to 64 bytes, and not the same. Any other value at the
place, as `Blinking` where `lit` is `Lit`, reads as off.

The place is one that nothing else writes: not one that a stated row or a capability but `stored-settings` shows, nor an
account's, nor a resource's `Id`, `Name` or `Description`, nor that of `enabledAt` or `restorePolicyAt`. The capture must hold
a value there of the kind of `lit` and `off`, and where it lists the allowable values, both must be among them. Redfish shows
the state at the place even where the set does not keep it there by `stored-settings`, and a client then changes it over IPMI
alone. An `IndicatorLED` that no stated row binds may be the place.

| Key | Holds |
|---|---|
| `at` | the place, such as `/redfish/v1/Systems/1#/LocationIndicatorActive` |
| `lit` | its value while the chassis shows itself |
| `off` | its value otherwise |

<!-- keys platform.IPMILAN -->

Each is a place or a constant, stated as the next table has it. One left out has the default here and is not settable. The
interface of a default is the first `EthernetInterface` that the controller's manager lists. Where the capture holds no value
at a default place, the parameter is zeros; but such a mask is 255.255.255.255 where there is no address either.

| Key | Holds |
|---|---|
| `address` | the address, as `192.0.2.10`; by default `/IPv4Addresses/0/Address` of the interface |
| `source` | where it comes from: `Static`, `DHCP`, `BOOTP` or `IPv4LinkLocal`; by default `/IPv4Addresses/0/AddressOrigin` of the interface |
| `mac` | the MAC, as `02:00:5E:00:00:01`; by default `/MACAddress` of the interface |
| `mask` | the subnet mask; by default `/IPv4Addresses/0/SubnetMask` of the interface |
| `header` | the time to live, the flags and the precedence of the IPv4 header, as six hexadecimal digits; by default `"404010"` |
| `arpControl` | 1 for gratuitous ARPs, 2 for ARP responses, 3 for both; by default `2` |
| `arpInterval` | the interval of gratuitous ARPs, in steps of half a second from one; by default `3` |
| `gateway` | the default gateway; by default `/IPv4Addresses/0/Gateway` of the interface |
| `gatewayMAC` | its MAC; by default zeros |
| `backupGateway` | the backup gateway; by default `0.0.0.0` |
| `backupGatewayMAC` | its MAC; by default zeros |
| `community` | the community string, of at most 18 characters of ASCII; by default `public`. A capture's is a secret: state a made-up one |
| `vlan` | the VLAN's id, 0 to 4094, where a constant is of a VLAN that is on, and 0 is none; by default `/VLAN/VLANId` of the interface, on as `/VLAN/VLANEnable` says |
| `vlanPriority` | the VLAN's priority, 0 to 7; by default `0` |

<!-- keys platform.IPMILANParameter -->

Each has `at` or `value`, and no place is that of two. The value at a place is what `value` would state: a text, or a number for
the ARP keys and the VLAN's. A null or an empty text there reads as zeros, but for the mask
of no address. A mask that `value` states always reads as that.

The capture must hold a value there that the parameter may have, or a null. A settable one needs a place whose value a PATCH
may write: on a resource that allows it, kept by `stored-settings`, which names the two places of a VLAN as `pointers`, and
with no stated row over it. The array that holds one, which a Set writes whole, has at most 4 KiB without its white space and
nests no deeper than a PATCH may. A resource that a relayed controller answers holds no place. `roost check` refuses any
other, and so do a start and a move to the set's level, by the set's file and the key, as `controllers/bmc/L1.yaml:
/ipmi/lan/address`.

| Key | Holds |
|---|---|
| `at` | the place, such as `/redfish/v1/Managers/1/EthernetInterfaces/1#/IPv4Addresses/0/Address` |
| `enabledAt` | the place, in the same resource, whose boolean turns a VLAN on; required with the `at` of `vlan`, and refused elsewhere |
| `settable` | whether Set LAN Configuration Parameters writes the place; by default `false` |
| `value` | the constant, a text or a whole number |

<!-- keys platform.IPMIControl -->

Each is an act, as the acts of [`reset`](capabilities.md#reset). A power cycle of a system that is off does nothing, whatever its
act.

| Key | Holds |
|---|---|
| `down` | power down; by default `off` |
| `up` | power up; by default `on` |
| `cycle` | power cycle; by default `dc-cycle` |
| `hardReset` | hard reset; by default `host-reset` |
| `diagnostic` | the diagnostic interrupt; by default `nmi` |
| `soft` | soft shutdown; by default `shutdown` |

<!-- keys platform.IPMIChannel -->

| Key | Holds |
|---|---|
| `number` | its number, 1 to 11; by default `1` |
| `limit` | the highest level a session on it may have, as a family names levels; by default `administrator` |

##### The system event log

IPMI serves a log that the set's [`event-log`](capabilities.md#event-log) models, the same one that Redfish has:

```yaml
capabilities:
  event-log:
    logs:
      events:
        service: /redfish/v1/Managers/1/LogServices/Events
        capacity: 512
        full: wrap
        entries:
          card-out:
            on: [{key: "f:card1.absent"}]
            entryType: SEL
            severity: Critical
            message: Card removed
            event: {generator: "0x0020", sensorType: Entity Presence, sensorNumber: 0x40, eventType: 0x6f,
              direction: deassert, data: "00"}
ipmi:
  sel: {log: events, clockAt: "/redfish/v1/Managers/1#/DateTime"}
```

<!-- keys platform.IPMISEL -->

| Key | Holds |
|---|---|
| `log` | the name of the log in `event-log`. Required |
| `clockAt` | the place of the controller's date and time, which shows its clock from then on. The capture must hold one there, in no array and in a resource that the BMC answers itself, and nothing but `stored-settings` may show a value at it. Left out, no client sets the clock over Redfish |
| `ntpAt` | the place of the boolean that says whether the controller's NTP is on, as `/redfish/v1/Managers/1/NetworkProtocol#/NTP/ProtocolEnabled`. The capture must hold one there, it is of no other key, and nothing but `stored-settings` may show a value at it. While it is true the controller's clock is the node's and neither surface sets it; a client turns it off there only where `stored-settings` keeps it, by name among its `pointers`. Left out, NTP is off, and how far the clock is from the node's is the client's to set |

An entry of the model is a record by its `event`. Each field must fit a record, or the set is refused: `generator` is two
bytes in hexadecimal, the low one first in the record, so `0x0020` is the controller; `sensorType` is a word of DMTF's or
a byte, as `0xc1`; `eventType` is at most 127. Data left out are `ff`. An entry without an `event` is in Redfish alone.

A captured entry is a record where it has all of one in the members that DMTF gives them: an `EntryType` of `SEL`, a number as
its id, `Created`, `GeneratorId`, `SensorType`, `SensorNumber`, and a `MessageId` of the form `0xNNaabbcc`, the direction and
event type and the three data bytes. Any other is in Redfish alone. The captured entries are taken in the order of their ids, as
the oldest first, whichever way round the capture lists them. The status lists the log, the entries that no record could
hold, and the places of the clock and of NTP.

Every time that the controller shows is of its clock, whether or not the set names a place for it. The
[operator guide](../guides/operator.md#the-controllers-clock) lists them.

##### Serial over LAN

<!-- keys platform.IPMISOL -->

`sol: {}` serves it with the defaults. A client sets each of `enabled` to `retryInterval` over IPMI, and the controller keeps
what it sets. The status lists each key, `manual` where the set states it, `provisional` where it is the default, and `client`
where a client set another. The [IPMI guide](../guides/ipmi.md#serial-over-lan) tells how it behaves.

| Key | Holds |
|---|---|
| `computer` | the computer whose console it is; by default the one that the controller powers. A set is refused where the hardware has no such computer |
| `enabled` | whether it may be activated; by default `true` |
| `level` | the lowest level of a session that may activate it, from `user` on; by default `user` |
| `accumulate` | how long output waits for more before it is sent, a multiple of `5ms` up to `1275ms`; by default `100ms` |
| `sendThreshold` | how many characters are sent at once, without that wait, 1 to 255; by default 1 |
| `retries` | how often output that the console does not acknowledge is sent again, 0 to 7; by default 7 |
| `retryInterval` | how long each of those waits, a multiple of `10ms` from `0s`, which sends them back to back, to `2550ms`; by default `100ms` |
| `bitRate` | the bit rate that the controller tells of: 9600, 19200, 38400, 57600 or 115200. It slows nothing. Left out, the parameters for it are not supported |

##### Sensor data records

A record is stated by its fields or given as bytes, and its sensors may read something of the machine:

```yaml
ipmi:
  sdr:
    - id: 0x0010
      full:
        {owner: 0x20, number: 0x30, type: 1, eventType: 1, units: {base: 1}, m: 5, resultExponent: -1, deassertionMask: 0x1000,
        readingMask: 0x08, capabilities: {thresholdAccess: 1, hysteresisSupport: 1}, positiveHysteresis: 4,
        thresholds: {upperNonCritical: 90}, idString: Card Temp}
      reading: {source: "q:card1.temp0"}
    - id: 0x0021
      compact: {owner: 0x20, number: 0x40, type: 0x25, eventType: 0x6f, readingMask: 3, idString: Card}
      reading: {source: "c:card1", states: {present: 1, absent: 2}}
    - raw: 000351c0040102a5a5
```

A key has the name and the value that the IPMI specification gives its field, and one left out is 0, false or empty. A field
that cannot hold its value, or that the specification reserves it in, is refused, as are a record id or a sensor that two
records have, a raw record that is broken or a header alone, at which a client may take the records to end, and a reading that
cannot work. So is a full record by its fields whose masks have a reading compared with a threshold that `thresholds` leaves out;
one of 0 is stated as 0. The refusal names the record by its place in the set and the key, as `/ipmi/sdr/1/reading/source`. A part
or a key of the machine that a reading names and the hardware can never have is refused by `roost check` for each machine that
the tree models, and as a node starts; the refusal names the file of the level too.

A source is what a [stated row](#controller-sets-controllerscontrollerlevelyaml) has, and the sensor reads the value that the
machine has there, with its noise, a hold, a freeze and what the controller believes in it, as a Redfish place of that source
does. IPMI only turns it into a raw value, the nearest that the record's factors have, and past their range the last. The two
differ where Redfish shows something else than the source has now:

- A place whose captured value is not the one that the machine starts with shows the captured one until the source moves.
- A metric report entry shows the value of its last refresh.
- A pin holds its place in Redfish alone.

A signal carries no unit, so nothing checks that the record's `units` are those of the signal or of the Redfish place.

The comparison status of a sensor with thresholds has hysteresis: a threshold that was reached stays so until the reading is
back past it by more than the record's hysteresis, where `hysteresisSupport` is not 0. The controller keeps the status and
judges it at each second of the machine, so it does not depend on who reads the sensor, or when. It starts afresh, from the
present reading alone, with a reading that is valid again, once the controller has booted, and after a crash. A snapshot holds
it, and a move to another level carries it to the sensor of the same owner, LUN and number there, where that has the same
source, factors and thresholds.

The status lists, by their ids, the records whose sensors read a `value`, those whose sensors have no reading, and those
served as bytes alone. None of them follows the machine, whatever Redfish shows.

<!-- keys platform.IPMIRecord -->

One form of a record, and for all but a raw one its `id`.

| Key | Holds |
|---|---|
| `id` | the record id, not 0 or `0xffff`, which ask for the first and the last record |
| `full` | a full sensor record |
| `compact` | a compact sensor record |
| `eventOnly` | an event-only record |
| `fruLocator` | a FRU device locator record |
| `controllerLocator` | a management controller device locator record |
| `raw` | a whole record with its header, in hexadecimal, at most 260 bytes; for a type that has no key here, or bytes that the fields do not give |
| `reading` | what the sensors of a full or a compact record read, a raw one included, where the controller owns them: `owner` is `0x20` and `channel` 0. Left out, they never have a valid reading |

<!-- keys platform.IPMIReading -->

Either a `source` or a `value`.

| Key | Holds |
|---|---|
| `source` | a signal, `q:<signal>`, for a full record whose factors can be inverted; a part's presence, `c:<part>`; or another key of the machine, such as `host.power`. A key of a computer that has no value yet, as `host.boot-enabled` before an override is set, gives no valid reading |
| `states` | for a source that is not a signal: by each text of it, the states asserted, as bits from the least significant on, 15 at most. A part is `present` or `absent`, and a power region `off`, `powering-on`, `on` or `powering-off`. A text not named asserts none |
| `value` | a raw value, or for a sensor without thresholds the states asserted, that never changes |

<!-- keys records.Full -->

| Key | Holds |
|---|---|
| `owner` | the slave address of the controller that owns the sensor, or an odd software id |
| `channel`, `lun` | the channel and the logical unit of the owner |
| `number` | the sensor's number, at most 254 |
| `entity` | what the sensor watches |
| `initialization`, `capabilities` | as below |
| `type` | the sensor type |
| `eventType` | the event or reading type; 1 is a sensor with thresholds |
| `assertionMask`, `deassertionMask` | the events that can be generated. For a sensor with thresholds, bits 12 to 14 of the first are the lower and of the second the upper thresholds that a reading is compared with |
| `readingMask` | the states that can be read, or the thresholds: those that can be read in bits 0 to 5, and those that can be set in bits 8 to 13 |
| `units` | the unit of the reading |
| `format` | the format of the raw value: 0 for unsigned, 1 for ones' complement, 2 for two's complement and 3 for no analog reading |
| `linearization` | the function applied to the reading, 0 for none |
| `m`, `b` | the factor and the offset, -512 to 511 |
| `bExponent`, `resultExponent` | the powers of ten of `b` and of the result, -8 to 7 |
| `tolerance`, `accuracy`, `accuracyExponent` | how exact the reading is |
| `direction` | the sensor's direction: 0 for not specified, 1 for input, 2 for output |
| `nominalSpecified`, `nominal` | whether there is a nominal reading, and its raw value |
| `normalMaximumSpecified`, `normalMaximum` | the same of the normal maximum |
| `normalMinimumSpecified`, `normalMinimum` | the same of the normal minimum |
| `maximum`, `minimum` | the sensor's range, as raw values |
| `thresholds` | the thresholds |
| `positiveHysteresis`, `negativeHysteresis` | the hysteresis of the upper and of the lower thresholds, as raw values |
| `oem` | a byte for the maker's use |
| `idString` | the sensor's name, empty or of 2 to 16 characters |

<!-- keys records.Compact -->

The keys that a full record has too are the same.

| Key | Holds |
|---|---|
| `owner`, `channel`, `lun`, `number`, `entity`, `initialization`, `capabilities` | as in a full record |
| `type`, `eventType`, `assertionMask`, `deassertionMask`, `readingMask` | as in a full record |
| `units`, `direction`, `positiveHysteresis`, `negativeHysteresis`, `oem`, `idString` | as in a full record |
| `fruLUN` | the logical unit of the FRU device |
| `shareCount` | how many sensors of consecutive numbers share the record |
| `modifierType`, `modifierOffset` | what is added to the name of each, 0 for a number and 1 for letters, and what it starts from |
| `entityIncrements` | true: the entity instance counts up with them |

<!-- keys records.EventOnly -->

| Key | Holds |
|---|---|
| `owner`, `channel`, `lun`, `number`, `entity`, `type`, `eventType`, `direction`, `oem`, `idString` | as in a full record |
| `fruLUN`, `shareCount`, `modifierType`, `modifierOffset`, `entityIncrements` | as in a compact record |

<!-- keys records.FRULocator -->

| Key | Holds |
|---|---|
| `accessAddress` | the slave address of the controller that gives access to the device |
| `logical` | true: the device is one of the controller's FRU devices |
| `device` | its FRU device id where `logical`, and else its slave address |
| `lun`, `bus`, `channel` | how it is reached |
| `deviceType`, `deviceTypeModifier` | the kind of device |
| `entity` | what it belongs to |
| `oem`, `idString` | as in a full record |

<!-- keys records.ControllerLocator -->

| Key | Holds |
|---|---|
| `address`, `channel` | where the controller is |
| `systemPowerNotification`, `devicePowerNotification` | true: it needs to be told of the ACPI power state of the system, or of the device |
| `static` | true: it is expected to be there at all times |
| `logsAgentErrors`, `logAccessErrors` | true: it logs the errors of the initialization agent, or of access to it |
| `eventMessages` | how the initialization agent sets up its event messages: 0 enables them, 1 disables them and 2 leaves it alone |
| `chassisDevice`, `bridge`, `eventGenerator`, `eventReceiver` | true: what it is |
| `inventoryDevice`, `logDevice`, `repositoryDevice`, `sensorDevice` | true: it has FRU, event log, SDR repository or sensor commands |
| `entity` | what it belongs to |
| `oem`, `idString` | as in a full record |

<!-- keys records.Entity -->

| Key | Holds |
|---|---|
| `id` | the kind of entity |
| `instance` | which of its kind it is, at most 127 |
| `container` | true: a logical group |

<!-- keys records.Initialization -->

| Key | Holds |
|---|---|
| `settable` | true: software can set the sensor up |
| `scanning`, `events`, `thresholds`, `hysteresis`, `sensorType` | true: the initialization agent sets it. `thresholds` is of a full record alone |
| `eventsEnabled`, `scanningEnabled` | true: so it is before the agent runs |

<!-- keys records.Capabilities -->

| Key | Holds |
|---|---|
| `ignoreIfAbsent` | true: the sensor is to be ignored where its entity is absent |
| `autoRearm` | true: its events rearm by themselves |
| `hysteresisSupport`, `thresholdAccess` | 0 for none, 1 for one that can be read, 2 for one that can be read and set and 3 for one that is fixed. Get Sensor Hysteresis and Get Sensor Thresholds give one that cannot be read as 0 |
| `eventControl` | how far its events can be turned off: 0 for each state, 1 for the sensor whole, 2 for the controller whole and 3 for not at all |

<!-- keys records.Units -->

| Key | Holds |
|---|---|
| `percentage` | true: the reading is a percentage |
| `base`, `modifier` | the units |
| `relation` | 0 for no modifier, 1 for base over modifier and 2 for base times modifier |
| `rate` | the time that it is per, 0 for none |

<!-- keys records.Thresholds -->

Each is a raw value. What the record's masks do not name is neither given nor compared with.

| Key | Holds |
|---|---|
| `lowerNonCritical`, `lowerCritical`, `lowerNonRecoverable` | the lower thresholds |
| `upperNonCritical`, `upperCritical`, `upperNonRecoverable` | the upper thresholds |

##### FRU inventory devices

A device is stated by its areas or given as bytes, and a text of an area may be one that Redfish shows too:

```yaml
ipmi:
  fru:
    - id: 0
      product:
        {manufacturer: {value: Synthetic}, name: {value: Node}, serialNumber: {source: "/redfish/v1/Chassis/1#/SerialNumber"}}
    - id: 1
      part: card1
      board: {manufactured: 2026-01-03, productName: {value: Card}, serialNumber: {source: "q:card1.serial"}}
    - {id: 2, raw: 01000000000100fec08201ffbe01}
```

Device 0 is the controller's own. A text that a source gives is read at each read of the device. Like what Redfish shows of the
same source, it follows a part that is replaced, a write over Redfish and what the controller believes, in the words that
Redfish has: `On` for a `host.power` of `on`. Give the identity of a part a source, and not a value, or the device keeps the old
one when the part is replaced. The two differ where Redfish shows something else than the source has:

- A pin holds its place in Redfish alone.
- A Redfish property whose captured value is not the one that the machine starts with shows the captured one until the source
  moves, and a key of the machine gives what the machine has.
- A key of the machine that has no valid value, as a `pending` firmware version once the image is the active one, gives an empty
  field. A Redfish property keeps the text that was captured at it, which the key does not tell. A place gives that text too.
- A signal's number is as the machine has it, and not in the form of a Redfish property.

A place gives an empty field while the controller cannot read its resource's own reading and the family drops such a resource, as
the sensor of a part that is gone.

A device that cannot be served as it is stated is refused, by its place in the set and the key, as
`/ipmi/fru/1/board/serialNumber`. So is one whose areas could pass their bounds once each text that has a source is as long as
a text can be. A part, a key of the machine or a place that it names and that is not there is refused by `roost check` for each
machine that the tree models, and as a node starts, and so is a source with a text that no area can hold as the machine starts;
the refusal names the file of the level too.

An area holds a text of 2 to 63 characters of Latin-1, or an empty one. A source may come to have another, as the serial number
of a part that replaced the first. The field is then empty, which says that nothing is told. Redfish shows the text as it is.

The status lists, by their ids, the devices without a text that has a source and those given as bytes, and of each other device
the keys of the texts with a `value`. The rest of such a device never changes either and is not listed: its types, its
language codes, the date of its board and its `multiRecords`. It lists too where the devices and the
[records](#sensor-data-records) do not agree: the devices but 0 that no `fruLocator` of the controller's own names, and the
records of such locators that name no device. A locator is the controller's own with `logical`, the `accessAddress` `0x20`, and
a `lun` and a `channel` of 0.

<!-- keys platform.IPMIFRU -->

The `id`, and either one area or more, or `raw`.

| Key | Holds |
|---|---|
| `id` | the device id, 0 to 254, which no other device has |
| `part` | the component that the device is on: while it is absent, or dark after a flash, the device is not there. Left out, the device is always there |
| `chassis` | the chassis info area |
| `board` | the board info area |
| `product` | the product info area |
| `multiRecords` | the records of the multi-record area, in order |
| `raw` | the whole contents, in hexadecimal, at most 65535 bytes, with or without a `part`. It is refused only where it is broken, so it may hold what the keys do not give, as an internal use area or a text in another form |

<!-- keys platform.IPMIChassisArea -->

| Key | Holds |
|---|---|
| `type` | the chassis type, as a number |
| `partNumber`, `serialNumber` | texts |
| `custom` | further texts, in order |

<!-- keys platform.IPMIBoardArea -->

| Key | Holds |
|---|---|
| `language` | the language code: 0, the default, or 25, which are English, whose texts are in Latin-1 |
| `manufactured` | when the board was made, as a date or with a time in UTC, cut to its minute: after 1996-01-01 and up to 2027-11-24T20:15:00Z. Left out, it is not told |
| `manufacturer`, `productName`, `serialNumber`, `partNumber`, `fileID` | texts |
| `custom` | further texts, in order |

<!-- keys platform.IPMIProductArea -->

| Key | Holds |
|---|---|
| `language` | as in a board area |
| `manufacturer`, `name`, `partNumber`, `version`, `serialNumber`, `assetTag`, `fileID` | texts |
| `custom` | further texts, in order |

<!-- keys platform.IPMIInventoryRow -->

| Key | Holds |
|---|---|
| `type` | the record's type, as a number |
| `data` | its bytes, in hexadecimal, at most 255 |

<!-- keys platform.IPMIText -->

Either a `source` or a `value`. A text left out is empty.

| Key | Holds |
|---|---|
| `source` | a key of the machine, as a [stated row](#controller-sets-controllerscontrollerlevelyaml) has, such as a part's serial number `q:<part>.serial` or a firmware's version `<part>.<firmware>.active`, but not a presence; or a place, a path and a pointer joined by `#`, whose text the capture holds and Redfish shows |
| `value` | a text that never changes |

### `emulation/<controller>.yaml`

[The emulation guide](../guides/emulate.md) walks through writing one.

`kind: Emulation`. Optional, one for each controller the topology lists; a file for another is refused as stray. It says
how a controller's own firmware image is run on an emulated board: one board, described here in full. Nothing is
inherited from another platform, from a family or from the tree's other files, so a controller that a different board
runs is a different file. It is the one place that names the emulator's board, its drives, its devices and its pins.

`roost check` reads this file as it reads every file of the tree, without an emulator. It says whether the file is well
formed and consistent with the tree. Only a run can tell whether an image boots by it.

The file holds `recipes`, at least one. Each recipe is for the firmware levels it lists, which are levels of the
controller in `topology.yaml`. A level is in at most one recipe. A recipe that lists no level is for every level, and
is then the file's only recipe.

<!-- keys platform.Emulation -->

| Key | Holds |
|---|---|
| `recipes` | the recipes, one for each set of levels |

<!-- keys platform.Recipe -->

| Key | Holds |
|---|---|
| `levels` | the controller's firmware levels it holds for; left out, all of them |
| `images` | the images it was tried with, each by its SHA-256 (64 lowercase hexadecimal characters, none twice); an image outside the list runs with a warning; may be empty |
| `machine` | the board: its type, options and memory |
| `globals` | settings for a device by `<driver>.<property>`, each a value |
| `devices` | devices added to the board, each on a bus, with an address where it has one |
| `storage` | the drives, in order; at least one `flash`, and the first entry is a `flash`, the boot flash |
| `environment` | the boot environment kept in the boot flash |
| `network` | the board's network ports, given to its network cards in the order listed |
| `links` | a device that joins this controller to another controller of the topology, and the network behind it |
| `lines` | the signal lines the controller drives or reads, by pin |
| `kcs` | the KCS channel the host interface uses, 1 to 4 |
| `ssif` | the SMBus interface the host uses in place of a KCS channel, with the keys below. Not with `kcs` |
| `console` | the controller's serial port that the host's console arrives on, `ttyS0` to `ttyS15`; not the controller's own console, which its boot arguments name |
| `i2c` | parts that tyto plays on the board's buses: a temperature sensor, an EEPROM, a register file, a clock or a power part, each at an address of a bus |
| `ready` | how long a start may take to answer |
| `clock` | where the controller keeps its date; left out, and with no `clock` part in `i2c`, the firmware is given no date |
| `usb` | the firmware's virtual USB hub, whose ports a host's virtual machine joins; left out, the controller has no USB toward the host |

<!-- keys platform.RecipeUSB -->

The firmware makes its virtual media and its host interface as USB devices on its board's virtual hub. tyto exports the
hub's ports, each on a socket in the controller's directory that the emulator listens at, and the `--vm` virtual machine of
the computer's host joins them, on a USB controller of their own, each port at a fixed place, where the host's boot entries
find a drive the firmware put there as any USB drive: a boot to a CD or a USB disk takes it when the VM has no image of that
kind. The host's first launch, which only proves its settings, joins none. A controller that restarts or
loses AC takes its devices from the host, and they come back with it. With a simulated host nothing joins the ports, and the
firmware sees no host. tyto reads none of the traffic and adds no media of its own: media is inserted by the firmware's own
interfaces. The emulator must have the devices that export a hub.

| Key | Holds |
|---|---|
| `hub` | the hub's path in the emulator's object tree, below `/machine` (as `/machine/soc/vhub`): parts of letters, digits, `.`, `_`, `:`, `+` and `-`, none starting with a `.`, at most 128 bytes |
| `driver` | the emulator's device type that joins the hub to the controller its ports are exported on, the hub's own; a name, as a device's `driver` is, and refused as one is |
| `ports` | how many ports are exported, 1 to 7 |

<!-- keys platform.RecipeImage -->

| Key | Holds |
|---|---|
| `sha256` | the digest of the image's bytes |

<!-- keys platform.RecipeMachine -->

| Key | Holds |
|---|---|
| `type` | the board's type; required |
| `options` | options of the board, by name |
| `memory` | its memory, a whole number of MiB, at most 8 GiB; left out, the board's own |

<!-- keys platform.RecipeDevice -->

| Key | Holds |
|---|---|
| `driver` | the device's driver |
| `bus` | the bus it is on |
| `address` | its address on the bus, 0x08 to 0x77; left out where the device has none |
| `options` | its options, by name |

<!-- keys platform.RecipeStorage -->

| Key | Holds |
|---|---|
| `as` | `flash` or `emmc` |
| `index` | the emulator's index of the drive on its interface, 0 to 15, none twice for an interface; left out, the next after the drives before it of that interface |
| `size` | its size, above 0: a flash at most 4 GiB, an eMMC at most 64 GiB; the flashes together at most 16 GiB |
| `pieces` | parts of the image copied into it; the rest is blank |
| `holds` | that the drive is a part's own flash, with the keys below, such as the host's BIOS flash; left out, it is the controller's |

<!-- keys platform.RecipeHolds -->

| Key | Holds |
|---|---|
| `component` | a part of `hardware.yaml` that the controller's wiring flashes |
| `firmware` | one of the part's firmware kinds; no two drives hold the same one |
| `format` | the layout of the image on it: `ffs`, the one there is |

A drive with `holds` is a `flash`, not the boot flash, states its `index`, has no `pieces`, and is at least 12 KiB in whole
blocks of 4 KiB. It is built to hold the version that the machine has active in that firmware of the part, which a capture or
bundle must give as 1 to 128 printable characters, or the node does not start. It is the part's from then on: a reset to
factory settings leaves it as it is.

The part takes its image from it when the computer is powered on. When the firmware asserts its power line for a computer
that is off, and the machine would start it, tyto reads the version on the flash and makes it the active one before the
computer starts. A flash whose bytes are not those it had when last read empties the settings staged for the host, as erasing
the chip would, even where the version on it is the same; a digest of them is kept beside the flash, so that a write made
while tyto was not running counts. A flash that holds no image the part would run (erased, or written in part) leaves
the version as it was, marked as failed. A flash with check bytes has a single wrong bit of a group put right. The firmware's
own tasks and inventory change nothing of the machine.

<!-- keys platform.RecipePiece -->

| Key | Holds |
|---|---|
| `at` | where in the drive the piece goes, within its size |
| `from` | where in the image the piece's bytes start; left out, at its start |
| `length` | how many bytes from `from` it holds; left out or 0, all the image holds from there |

<!-- keys platform.RecipeEnv -->

| Key | Holds |
|---|---|
| `at` | where in the boot flash the environment lies |
| `size` | its size, 8 bytes to 1 MiB; `at` and `size` lie within the boot flash |
| `set` | the variables, in order, at least one: a name of 1 to 64 printable characters without `=` or a space, and a value of printable ASCII or `{mac: <port>}`, which is the address of a port of `network` |
| `replace` | `true` has a region that holds no readable environment written over; by default it is left as it is |
| `defaults` | where the image holds its boot loader's built-in variables, taken under the file's where a region is written from nothing; within one piece of the boot flash |

The variables are stored as `name=value` and a NUL each, a final NUL, and must fit in `size` less the 4 bytes of the
checksum. A value never carries a control character.

At each start the region is read. Where it is blank (all `0xFF`, as a flash never written reads, or all `0x00`), the
file's variables are written alone. Where it holds an environment, the file's variables are put back in it, and the
firmware's others are kept; one that already holds them as they should be is not written at all. Where it holds anything
else, such as an environment torn by a write cut short or one of a layout tyto does not read, it is the firmware's own and
is left as it is, and the node's log says so; the start goes on. With `replace: true` such a region is written as a blank
one is.

At each reset of the board the region is looked at again: where it no longer holds the file's variables, as after an update
that wrote the whole flash, the emulator is ended and started again on the same flash with them put back. That is done once a
start: a firmware that loses them again boots as it is, and the node's log says so.

A region written from nothing takes `set` alone, and so drops the variables that are built into the boot loader, unless
`defaults` names where the image holds them. They are read from the boot flash, where the piece that holds them puts them,
so that after an update the boot loader now in the flash gives them; a list that cannot be read there leaves the region as
it is.

<!-- keys platform.RecipeDefaults -->

| Key | Holds |
|---|---|
| `at` | where in the image the list starts |
| `size` | how many bytes it lies within, 1 byte to 1 MiB |

The list is each variable as `name=value` and a NUL, ended by an empty one, with no checksum. A list that does not end
within `size`, or has an entry with no name or no `=`, refuses the start.

<!-- keys platform.RecipePort -->

| Key | Holds |
|---|---|
| `port` | the port's name, none twice |
| `serves` | the port the controller's Redfish service is reached on; exactly one port has it |

<!-- keys platform.RecipeSSIF -->

| Key | Holds |
|---|---|
| `bus` | the board's bus that the firmware is a target on |
| `address` | the address it answers at, 0x08 to 0x77, not one of a device or part of that bus |

<!-- keys platform.RecipeLink -->

| Key | Holds |
|---|---|
| `to` | the controller of the topology it joins |
| `as` | the device's driver |
| `bus` | the bus it is on |
| `options` | its options, by name |
| `net` | the IPv4 network behind it, a prefix of 8 to 30 bits |
| `peer` | the other end's address, within `net` |
| `port` | the port of `peer` that the link reaches, 1 to 65535; left out, 80 |

The firmware reaches `port` of `peer` and nothing else behind the link. A linked controller that is simulated answers there
in plain HTTP as its own tree: one the BMC relays to with no login, as it answers the BMC, and the BMC as it answers any
client, so that the firmware logs in to it as to a BMC; one that is emulated gets the bytes untouched at that port of its own
firmware, which its emulator forwards too, and only while that firmware answers: otherwise the stream is closed. An
answer that the firmware does not take within 10 seconds closes the stream. The emulator carries every connection of the
firmware to that port over one stream, with nothing to tell them apart: a link serves one connection at a time, and
connections open at once mix their bytes.

Only the BMC is wired to the host, so only `bmc.yaml` has `lines`, `kcs`, `console` and `i2c`: the file of another
controller that names one of them is refused there.

<!-- keys platform.Line -->

| Key | Holds |
|---|---|
| `pin` | the pin: `gpio`, a bank (`A` to `Z`, `AA` to `AC`) and a digit 0 to 7 |
| `active` | the level that means asserted, `low` or `high`; required |
| `name` | a note, up to 64 printable characters |
| `delay` | how long the line waits to change, by its edge; none for an output or a button |
| `mode` | `level`, on `power-out` alone: the line is a level that the computer's power follows. Left out, its assertion is a press of a button |

<!-- keys platform.LineDelay -->

| Key | Holds |
|---|---|
| `assert` | the wait before it is asserted, a duration with its unit, `0s` to `1s` (`20ms`), not a bare number; none if left out |
| `deassert` | the wait before it is released, as `assert` |

The keys of `lines` are `power-out`, `reset-out`, `nmi-out`, `standby-good`, `power-good`, `host-ready`, `post-complete`,
`power-button`, `reset-button`, `nmi-button`, `id-button`, `sio-power-good`, `sio-s5` and `sio-on-control`. No two lines
share a pin.

<!-- keys platform.RecipeI2C -->

A part is played by tyto, over a socket that the emulator listens at, and is a device that the board's bus has at its address.
The kind says which of the other keys the part takes; it takes all of its own and none of another's.

| Key | Holds |
|---|---|
| `bus` | the bus, by the emulator's name for it |
| `address` | the part's address, 0x08 to 0x77, not shared with another device or part of the bus; a part behind a multiplexer shares it only with the parts of other channels |
| `kind` | `sensor`, `eeprom`, `cpld`, `cpld-config`, `clock`, `pmbus` or `pldm`, which every part states |
| `signal` | of a `sensor`: a signal of `hardware.yaml`, whose reading in degrees Celsius is the part's |
| `size` | of an `eeprom`: its size in bytes: 128, 256, 4 KiB, 8 KiB, 16 KiB, 32 KiB or 64 KiB, which are the 24C parts that take one address of their bus; up to 256 bytes the part takes one byte of address, above it two |
| `fru` | of an `eeprom`: the id of the FRU device of the controller's IPMI that it holds, which the controller's set at every level that the recipe holds for must list |
| `registers` | of a `cpld`: its registers, at least one |
| `chip` | of a `clock`: the chip it is, `nct3018y`; of a `pmbus`: `mp5990`, `xdp710` or `ltc4287`; of a `cpld-config`: `lcmxo2-4000hc` or `lcmxo3lf-4300c` |
| `of` | of a `pmbus`: the component of `hardware.yaml` the part is, which has power of its own; of a `pldm`: the component it updates, which the controller must flash; of a `cpld-config`: the component whose design it holds, which no other `cpld-config` names; of a `cpld`, optional: a component with a `cpld-config` |
| `signals` | of a `pmbus`: a signal of `hardware.yaml` for each of `vin` and `vout` (volts), `iout` (amperes), `pin` (watts) and `temp` (degrees Celsius), all of them and no other |
| `shunt` | of an `ltc4287`: the shunt it measures its current across, 1 to 10000 micro-ohms, as the board's device tree states it |
| `mux` | the multiplexer of the board's the part is behind, where it is behind one |
| `controller` | of a `pldm`: the address of the controller's own endpoint, which the device writes to on the bus itself, behind a multiplexer or not, 0x08 to 0x77, held by no part of the bus or its channels |
| `firmware` | of a `pldm`: the firmware of `of` that it updates; of a `cpld-config`: the firmware kind of `of` that is the design |
| `iana` | of a `pldm`: the IANA enterprise number it tells of itself, not 0 |
| `uuid` | of a `pldm`: its UUID, 36 characters of lowercase hexadecimal in groups |
| `component` | of a `pldm`: the identifier of its one firmware component, not 0 |

A `sensor` is a part of the LM75 kind: a temperature register of nine bits in halves of a degree, rounded and kept to
-55 to 125 C, a configuration register and the two limits, which the firmware may write and which keep what it wrote until the
emulator ends. It does not answer where its signal cannot be read, as when the part that has the signal has no power. A
pointer past the last register is refused, and so is every byte written after it in that transfer.

An `eeprom` holds the FRU device as the controller's IPMI serves it, in the IPMI FRU form, and blank (0xff) after it. It
follows the device: when the device's contents change, the part holds the new ones, and what the firmware wrote is lost then, and
not before. A device longer than the part is left out with a line in the log. A node at a level whose set lists no device
of the id has no part there, with a line in the log; a node with an emulated controller cannot be moved to another level.
A write takes effect at once, round its page, and a read goes on round the whole part.

A `cpld` is a file of 256 registers read through a pointer that moves on at each byte; the firmware cannot write one. A
read answers from the file as it was at the read's start, so that one read never mixes two states of the machine. A
register the file does not name reads as 0.

A `cpld-config` is the configuration port of a MachXO2 or MachXO3 class CPLD, which a programmer writes over I2C. It also
answers three addresses above its own, where any write resets the port, so its address is at most 0x74. The design is opaque:
only its 32-bit usercode and whether it is whole are known. At the start the usercode is the machine's active version of `of`,
read as 1 to 8 hexadecimal digits (0 where it is none, with a line in the log). What is written to flash takes force when the
part configures itself again: when its own supply returns (AC restored or cycled, `of` reseated or put back), when told to
refresh, or on leaving offline programming. A power cycle of a computer alone is none of these. The machine then has
that usercode, as 8 hexadecimal digits, as the active version of `firmware`, or, where the flash was erased and not finished
(DONE not programmed, or no page written), the firmware marked failed and the version as it was. An update cut by a loss of AC
leaves it so. A blank part's port still answers, so that another attempt recovers it, and a `cpld` with the same `of` does not
answer meanwhile. Nothing else follows that the model does not say.

The port takes the sysCONFIG commands to identify, enable, erase, program, read back and finish. Busy is counted in polls of
the busy flag or of the status, not in time: an erase answers busy twice, DONE once, a page not at all. Bytes past what a
command takes are ignored. A read takes one page of 16 bytes. The user
flash, the feature row and the security commands are accepted and kept without effect. Not modelled: the SRAM, the design
stopping during offline programming and multi-page reads. The port does not answer where `of` is absent or dark.

A `clock` is a real-time clock chip, `nct3018y`, for a board whose firmware keeps its date in one. It tells the controller's
clock, the node's time and the controller's offset from it, in the years 2000 to 2099, with a weekday counted from 0 on Sunday.
A write that stops with the time registers holding a valid time makes it the controller's offset, kept through a reset and a
loss of power; a write that leaves no valid time, or is cut off, changes nothing, and the registers read the controller's clock
again. The registers hold what is written for one write only: a firmware that writes the day and the month in two writes has
each taken with the rest of the controller's date, or refused where that is no date, so a date is set as one block, as drivers
write it. The bits of the time registers that the chip ignores are ignored. Its status register always says that the battery
holds the time, its alarms, control and clock-out keep what is written and do nothing, and its part register reads 0. A recipe
with a `clock` part has no `clock` key: the two are refused together.

<!-- keys platform.RecipeMux -->

`mux` puts a part of any kind on a channel of a multiplexer of its bus, such as a PCA9548. The emulator names the channel
only where the board gives the multiplexer no name of its own. The multiplexer's address is taken on the bus and on every
channel of it; a part behind it may not take the address of a device or part on the bus itself, which answers on every channel;
and two channels may each have a part at one address.

| Key | Holds |
|---|---|
| `address` | the multiplexer's address on the bus, 0x70 to 0x77 |
| `channel` | the channel, 0 to 7 |

A `pmbus` is a power part, an efuse or a hot-swap controller, answering PMBus as its Linux driver reads it: its identity, its
readings in the chip's own format (each rounded half away from zero and held to the register's range), limits and
OPERATION, which the firmware writes and which last until the emulator ends and do nothing else, and status registers. It has
the limit registers its chip's data sheet lists. A reading past a warning or fault limit sets its status bit, which stays
until the firmware clears it and is set again while the reading stands past it. A reading that only reaches a limit is past it
for the input-voltage limits and the output under-voltage warning of an `xdp710` and the temperature limits of an `ltc4287`,
and not for any other; a limit nothing has set is crossed by no reading. The temperature warning and fault limits of an
`mp5990` start at 110 and 125 C, and those of the others where no temperature of a board reaches them. An `xdp710` keeps its
output over-voltage and input power warning limits and sets no status bit for them. A command the part has
not is refused and said in `STATUS_CML`; a reading whose signal cannot be read is refused. The part refuses its address while
`of` is absent or dark, and its status word says it is off while `of` has no power. A signal of `of` itself cannot then be
read, so what the part measures with its load off, such as its input voltage, names a signal of a component that keeps its
power. Each offers packet error checking: a write with a wrong code takes nothing and is said in `STATUS_CML`, a write without
one is taken, and a read gives the code after its data.

A `pldm` is a PLDM firmware device over MCTP on I2C, with one component. It takes the controller's writes at `address`
and writes its own frames to `controller`. It pulls an image of at most 64 MiB, counts and hashes it, and keeps none of
it; the version it was told is written into the machine by the part's firmware rule, as a flash of the controller's.
A restart of the BMC leaves the device its endpoint ID and its update, an apply under way included, and makes an image that
waits for a `controller-reset` active; a loss of AC makes it a new one.
The firmware must have an MCTP node on that bus and must be told of the endpoint; neither is done by this file alone.
For the public image with a PLDM daemon, the live test does both at the BMC's shell over SSH and updates the device
through that daemon's own path (a package in `/tmp/images`, activated over D-Bus), not through the firmware's Redfish.

<!-- keys platform.RecipeRegister -->

| Key | Holds |
|---|---|
| `at` | the register's place, 0 to 255, which no other register of the part has |
| `reads` | `presence`: 1 where the component `of` is there and 0 where it is absent or dark; `power`: 1 where the component or computer `of` is on or turning off, with a power region in the hardware's statechart; `version`: the number of the version of the active firmware that `field` names |
| `of` | the component, or for `power` the component or computer |
| `firmware` | of `version` alone: a firmware kind that the component lists |
| `field` | of `version` alone: which of the version's dotted numbers, from 0 to 3, which is 0 where it is left out; the register is 0 where the version has none such or it is over 255 |

<!-- keys platform.RecipeReady -->

| Key | Holds |
|---|---|
| `within` | how long a start may take before it is told as not ready, above 0 and at most 30m; by default `3m` |

<!-- keys platform.RecipeClock -->

| Key | Holds |
|---|---|
| `rtc` | the layout of the real-time clock's registers: `two-counter`, a time and a date counter, the only one |
| `at` | the physical address they start at, a whole word, with 20 bytes of the 32-bit space from it |

With a `clock` the firmware is given the node's time on the computer's RTC, with the controller's own offset from it, before
it runs and at each reset, written through the emulator's debug port, a socket in the controller's directory. The registers
are read every 5 seconds; a difference of 2 seconds or more that a second read confirms is a set by the firmware, and is kept
as the controller's offset across resets and AC loss. A set made less than 5 seconds before an AC loss can be lost. Where the
debug port does not answer, the log says so and the run goes on without a date. A file without `clock` gives no date: a board
whose clock is a chip on I2C keeps whatever that says.

`kcs`, `ssif` and `console` say how the host's channels are wired, and a run joins the board to them. The host has one
interface to the firmware for IPMI, and its kind follows the firmware: a `kcs` channel gives the host's VM an ISA KCS port, an
`ssif` gives it an SMBus device at that address, and a recipe with neither gives it none. Over it the host's requests reach the
firmware one at a time, and the firmware's answers go back. The node uses the same interface for the BIOS's ask (see [the
serve guide](../guides/serve.md#the-host-of-an-emulated-bmc)). The board's UART for `console` is joined to the host's console in
both directions: what the host writes to its serial console is typed at that port, and what the firmware writes to it is typed
at the host. A recipe whose `console` is the UART that the firmware's own console is on is refused when the node opens.

The `lines` join the firmware's pins to the node's machine, for the computer the BMC powers. A line the file does not name is
never touched. Every line named is set before the firmware runs and again at each reset of the board, whoever made it: the
outputs to their inactive level, the inputs to what the machine holds then, the buttons released. A line is set again only
where its level changes.

The inputs that change together, as they do when the computer turns on or off, are set one at a time in the order the file
lists them, each once the emulator has answered the set before it. An input with a `delay` for its edge waits that long on
the node's clock first, from the input set before it or from the change where it is the first, and the inputs after it wait
with it; a change that comes meanwhile waits too, but an operator's press of a button is shown at once. Where a line before
it is set when its wait ends, as one of a change that came meanwhile, it waits its delay again from that line. An input with
no delay is set right behind the one before it, and an input whose level has gone back by the end of its wait is not set. A
reset of the firmware ends a wait, as every line is put at rest. A board's lines follow its power good by some milliseconds,
and a firmware may miss an edge that comes close behind another of its bank: the delays say how far apart they come. The
bound is a second, past which a firmware's watchdog for its power good would already have given up on the board.

| Line | What it does |
|---|---|
| `power-out` | the firmware's power line. With `mode: level`, asserted it orders the computer on and released it orders it off at once, however long it is held; the line also orders as it stands when it is first read after the controller is powered, at the node's start and as AC is restored, so a line that is released then orders a computer that is on off. After a reset of the firmware, a factory default or a start over, only a change of the line orders, and a computer that runs is left running. A change while the computer is in a power transition is followed as the transition ends, unless the firmware is reset or stopped first. Left out, it is the power button. A press acts where it begins: on a computer that is off it turns it on, and on one that is on it asks its OS to stop. Held 4 seconds, with the computer on or powering on and the press not the one that turned it on, it turns the computer off at once. Releasing it earlier does nothing more |
| `reset-out` | asserted, resets the computer |
| `nmi-out` | asserted, sends the computer an NMI |
| `standby-good` | asserted while the firmware runs |
| `power-good`, `sio-power-good`, `sio-on-control`, `host-ready` | asserted while the computer is on or turning off |
| `sio-s5` | asserted while the computer is off |
| `post-complete` | asserted while the computer is on and its boot has reached its last state, or on where it has no boot progress |
| `power-button`, `reset-button`, `nmi-button` | asserted while an operator's press of the button is shown: a quarter of a second for a press, five seconds for a hold of the power button. The machine does what the press asks as it would without the firmware; the firmware only sees it. A press while the firmware does not run is shown to no one, and a reset of the board ends one shown |
| `id-button` | never asserted |

The outputs are read every 20 milliseconds. The machine may refuse what an output asks, as it refuses a controller's request
for its own reasons, and the order is not given again. A pin the emulator refuses is named once in the log, by its line, and
the run goes on.

A size is a whole number of bytes, written in decimal or as `0x` and hexadecimal digits, or a whole number of `KiB`,
`MiB` or `GiB` (`64MiB`). A piece with no `length` is judged by its `at` alone when the file is checked, and against
the image's size when the storage is built. A build writes at most 16 GiB: each flash's size, and of each eMMC's pieces
the blocks that are not all zeros. Pieces of one drive may not overlap.

#### What is refused, and why

tyto builds the emulator's command line, and owns its sandbox, its sockets, its drives and its networks. The names in
the file that reach the emulator's own syntax are the board's type, the options and globals, a device's or link's driver
and bus, `i2c` buses, and the path and driver of `usb`'s hub. A name is lowercase letters, digits, `.`, `_` and `-` and starts with a
letter or digit. A value is a bool (given as `on` or `off`), a whole number or a text of letters, digits and `.`, `:`,
`+`, `_` and `-`, at most 64 bytes. So a comma, an equals sign, a space or a control character never reaches the command
line, and a slash only in the hub's path, whose form is its own.

Anything that opens a file, socket or program of the host is refused: an option or a global's property that names a
character device, a network device, a drive, a sound backend, a file or path, a script, a descriptor, a socket, a
forwarding, a kernel, a firmware, a memory backing, an accelerator, a packet dump or a log; a driver that loads a file,
passes a host device through (VFIO, vhost, USB host or redirection, host input, Xen, TPM, smart card), keeps variables in
a file, shares a directory, or takes a character device or a list of network devices. A property is also refused by its
shape, whatever device has it: a numbered `chardev` (`chardev3`), and any that ends in `file` or starts with `pcap`.

The names follow QEMU 11.1.3. A new QEMU is first listed again: `-device help`, then `-device <driver>,help` for each
driver and each other type a global can reach, and `-machine <type>,help` for each board, each property that takes a
text, a backend's name or a link read for whether it opens anything of the host, and what does is added to the list.

A file is also refused for:

- an unknown key, at the mapping that holds it;
- a `usb` hub path outside its form, a hub driver that is missing or refused as a device's driver is, or ports outside 1
  to 7;
- a level that is no level of the controller, or is in two recipes;
- a size that is no whole number of bytes, KiB, MiB or GiB, or is out of its bound;
- a piece outside its drive or over another;
- an environment outside the boot flash, whose variables do not fit, or that sets a variable to the address of a port
  that `network` does not list;
- no serving port, or more than one;
- a line outside the list above, a pin the board has not, a pin of two lines, or a line with no `active`;
- a delay outside 0 to 1 second, or a delay on an output or a button;
- a signal, component, firmware or computer that `hardware.yaml` lacks, or a link to a controller that the topology lacks;
- a part of no kind or a kind outside the list, a key that the part's kind does not take or lacks, an EEPROM of a size outside
  the list or of a FRU device that the controller's set at a level that the recipe holds for does not list, a register outside 0 to 255 or in use,
  and a read outside the list.

Each refusal names the file and the place of the field, and never quotes what the file said.

What is not in the file: no path, no image and no emulator program. Those are given when serving, so the same file serves
on any machine and the image's bytes never enter the roost.

A recipe, with the SDK image's file as its example. Its boot arguments put the controller's own console on `ttyS4`, while
`console: ttyS2` is the port the host's console would arrive on: two ports, not one named twice.

```yaml
apiVersion: tyto/v1
kind: Emulation
recipes:
  - levels: ["v11.01"]
    images: [{sha256: "78edb5c2b18c3fc253a035d324594f0b4df13c9f292867e8f7bbdde9ad3fc72f"}]
    machine: {type: ast2600-evb}
    storage:
      - {as: flash, size: 64MiB, pieces: [{at: 0}]}          # the image fills the boot flash
    environment:
      at: 0x140000
      size: 128KiB
      set:
        bootargs: console=ttyS4,115200n8 root=/dev/ram rw
        loadaddr: "0x83000000"
        bootcmd: "bootm start && bootm loados && bootm ramdisk && bootm fdt && bootm prep && bootm go"
        ethaddr: {mac: eth0}
        eth1addr: {mac: eth1}
    network: [{port: eth0, serves: true}, {port: eth1}]
    lines:
      power-out: {pin: gpioG0, active: low}
      reset-out: {pin: gpioG1, active: low}
      power-good: {pin: gpioG4, active: high}
      sio-power-good: {pin: gpioG5, active: high, delay: {assert: 20ms, deassert: 20ms}}   # 20 ms behind the line before it
    kcs: 3
    console: ttyS2
    i2c:
      - {bus: aspeed.i2c.bus.4, address: 0x4a, kind: sensor, signal: gpu1.temp}
    ready: {within: 3m}
```

## Machines: `machines/*.yaml`

`kind: Machine`. A machine is plain data: the resources a BMC serves and the way it answers, from which a test builds
its fixture. A set's primary capture may name one, so it is also the capture a platform tree models. A resource,
failure or edit with a condition (`when`) is there only in the variants whose switches meet it.

<!-- keys roost.Oracle -->

| Key | Holds |
|---|---|
| `family` | its family, the roost's or tyto's |
| `platform` | the platform tree that models it; optional |
| `platformId` | the platform id a capture of it records |
| `switches` | the names of its variants, at most 16; each a lower-case letter, then up to 31 letters, digits or `-` |
| `identity` | the identifying values its bodies hold |
| `styles` | how each style writes its answers, by a name the machine picks and its resources name in `style` |
| `errors` | the error forms its answers name, by name |
| `errorCodes` | the error object's codes |
| `answers` | its answers to what is not a resource |
| `hostOff` | the machine with its host off |
| `resources` | its resources |
| `failures` | paths it answers with an error |

<!-- keys roost.Identity -->

| Key | Holds |
|---|---|
| `class` | `account`, `cert`, `freetext`, `ip`, `mac`, `name`, `secret`, `serial`, `session`, `timestamp` or `uuid` |
| `value` | a value of that class |

A header is `[name, value]`, or `[name, value, mark]` for one written only on a resource whose `marks` hold the mark.
A value that is exactly a fill is filled in as the answer is written. A style's headers take `${type}`, `${length}`,
`${allow}`, `${link}`, `${date}` and `${skewed}`, and `${etag}` where the style has an `etag`. An error form's take
`${type}`, `${length}` and `${date}`. A header put first (`first`) takes none. A value holding `${` anywhere that is not
exactly a fill its place takes is refused, so that a fill added later never changes what a header written now means.
Each part is at most 256 bytes.

<!-- keys roost.AnswerStyle -->

| Key | Holds |
|---|---|
| `encoding` | `compact` (the default), `sorted` (every object by member name) or `indented` |
| `indent` | the spaces of `indented`, 1 to 8; two where left out. A zero is refused: leave the key out for the default |
| `etag` | its ETag; none where not given |
| `contentType` | its content type |
| `headers` | its 200's head, in order |
| `skew` | how far behind its true time its `Date` runs, where a header is `${skewed}`; none where not given |

<!-- keys roost.Skew -->

| Key | Holds |
|---|---|
| `behind` | at least this far behind, a duration in whole seconds such as `3s`; none where not given |
| `spread` | and up to this much more, in whole seconds; none where not given |

<!-- keys roost.ETag -->

| Key | Holds |
|---|---|
| `digits` | the hex digits, 1 to 64, of a hash of the body |
| `withPath` | true: the hash covers the path and the body |
| `seeded` | true: drawn from the seed, not hashed |
| `upper` | true: upper-case digits |
| `quoted` | true: in quotes |
| `weak` | true: weak, `W/"..."`; needs `quoted` |
| `inBody` | true: the body carries it as `@odata.etag`; ignored when `seeded` |

<!-- keys roost.ErrorForm -->

| Key | Holds |
|---|---|
| `contentType` | its content type |
| `headers` | its head, in order |
| `body` | its body where an answer gives none; at most 4 KiB |

<!-- keys roost.ErrorCodes -->

| Key | Holds |
|---|---|
| `code` | the prefix of the error object's code |
| `messageId` | the prefix of each message's id |
| `message` | the error object's message |

<!-- keys roost.Answers -->

| Key | Holds |
|---|---|
| `unauthorized` | the answer to a request with no good credentials |
| `missing` | the answer to a path it does not have, by the prefix it falls under; the first that matches |
| `select` | the members a `$select` answers with |
| `top` | the answer to a `$top` |
| `only` | true: `only` is answered |
| `expand` | true: `$expand` is answered |
| `notModified` | the paths a matching `If-None-Match` answers 304, and its form |

<!-- keys roost.Answers.missing -->

| Key | Holds |
|---|---|
| `under` | a path prefix; `""` for every path |
| `form` | an error form of `errors` |

<!-- keys roost.Answers.notModified -->

| Key | Holds |
|---|---|
| `form` | an error form of `errors` |
| `paths` | the paths |

An answer's error object names a code and a message of the Base registry, both required, with the message's
arguments; `${path}` in an argument is the path asked for, and any other `${name}` in one is refused.

<!-- keys roost.ErrorObject -->

| Key | Holds |
|---|---|
| `code` | the code's own part, after the prefix the machine's `errorCodes.code` gives |
| `messageId` | the registry message, after the prefix the machine's `errorCodes.messageId` gives |
| `args` | the message's arguments, in order, each as written |

<!-- keys roost.Answer -->

| Key | Holds |
|---|---|
| `status` | the HTTP status; for `unauthorized` and `top`, 100 to 599 and needed |
| `form` | an error form of `errors` |
| `body` | a body as given |
| `error` | an error object, as above |
| `first` | headers `[name, value]` put first, with no fills |

<!-- keys roost.HostOff -->

| Key | Holds |
|---|---|
| `dark` | the styles that go dark, each one of `styles` |
| `status` | the status their resources answer while dark, 400 to 599; needed |
| `form` | the error form they answer in |
| `edits` | changes to what still answers |

<!-- keys roost.HostOff.edits -->

| Key | Holds |
|---|---|
| `when` | its condition |
| `path` | the resource |
| `pointer` | the JSON Pointer within it |
| `value` | the value written there, as YAML |

A resource has exactly one of `body`, `text` and `collection`; `build` needs a `body`.

<!-- keys roost.Resource -->

| Key | Holds |
|---|---|
| `when` | its condition: switches, each on, or off after a `!` |
| `path` | its path under `/redfish`, with no empty, dot or escaped segment, query or fragment |
| `style` | the style that writes it, one of `styles` |
| `allow` | its `Allow` header |
| `marks` | marks that turn on marked headers; at most 8 |
| `build` | the DMTF schema whose builder writes the body's head, as `ComputerSystem` |
| `version` | the schema version, as `v1_20_0` |
| `body` | the body, a JSON object as YAML |
| `text` | a body that is not JSON |
| `contentType` | its content type, over the style's where given; an empty string is refused |
| `collection` | a resource collection |

<!-- keys roost.Collection -->

| Key | Holds |
|---|---|
| `type` | the collection's DMTF type, as `SessionCollection` |
| `name` | its `Name` |
| `members` | its members' paths, in order |
| `undescribed` | true: it has no `Description`; otherwise its `Description` is its name |

<!-- keys roost.Failure -->

| Key | Holds |
|---|---|
| `when` | its condition |
| `path` | the path |
| `status` | the HTTP status, 400 to 599; needed |
| `form` | an error form of `errors` |
| `body` | a body as given |
| `error` | an error object, as for an answer |

A machine is refused when it names a family neither the roost nor tyto has, or a platform tree the roost does not have,
and when a name it uses is not declared, two resources or failures take one path in one variant, or a short field or
body is over its bound.

### What a machine offers a scenario

`roost check` and the scenario runner derive what each machine offers, so that a scenario runs only where it can:

- every capability that a set of its platform tree switches on, in any bundle;
- `divergences`, where the tree's register lists one;
- `firmware-steps`, where the tree has a `firmware-steps.yaml`;
- `relay` when its family relays one controller, `relays` when it relays two or more;
- `host-off`, when it has `hostOff`;
- `ipmi`, where a set of its platform tree has an `ipmi` block, in any bundle;
- `ports`, `sensors` and `metric-report`, when a resource it has with every switch off is built as `Port`, `Sensor`
  or `MetricReport`.

A case written for one relay never runs on a machine with several.

A scenario that takes the act `desync-arm` or `desync-clear` must have `desync` in its `needs`, and one that takes
`update-expect`, `update-expect-clear`, `update-refuse`, `update-refuse-clear`, `update-stall` or `update-stall-clear` must
have `firmware-update`; `roost check`
refuses it otherwise.

## Scenarios: `scenarios/*.yaml`

`kind: Scenario`. A scenario is plain data: a list of steps run against each machine that has what it needs. It has no
branch, no expression and no loop but `each` and a wait's `retry`. A placeholder is a whole name in braces: `{root}`, `{item}`, `{<role>}`
for each of `roles`, `{<name>}` for each of `with`, and `{$<name>}` for what a step saved earlier. Nothing is evaluated.

<!-- keys roost.Scenario -->

| Key | Holds |
|---|---|
| `needs` | the features and capabilities a machine must offer, none twice |
| `roles` | the family roles whose placeholders it uses; at most 32, never `root` or `item` |
| `with` | its parameters: a JSON scalar, or a list of strings |
| `start` | the bundle the node starts on |
| `machines` | by machine name, a start and parameters of its own |
| `checks` | named expects, each used by its name where an `expect` goes; see below |
| `schedule` | operator acts the node holds ahead of time, at most 256; see below |
| `require` | read-only checks run first; a machine that fails them is not run |
| `steps` | the steps, at least one unless there is a `schedule`, and never an empty list; with `require`, at most 1024 |

`needs` takes the capability names of [capabilities.md](capabilities.md) and the features above: `relay`, `relays`,
`ports`, `sensors`, `metric-report`, `host-off`, `ipmi`, `divergences` and `firmware-steps`. A need tyto does not know is
refused; a scenario that no machine of the roost can run is not.

<!-- keys roost.Start roost.BundleStep -->

| Key | Holds |
|---|---|
| `bundle` | a bundle of the machine's platform tree |

A machine starts, and moves, on the switches its capture at that bundle turns on: those of the primary capture of the set the
bundle exposes, when it names the machine, and none otherwise. A scenario cannot name switches.

<!-- keys roost.Override -->

| Key | Holds |
|---|---|
| `start` | the machine's own start |
| `with` | its own values of parameters the scenario declares, each of its kind |

<!-- keys roost.ScheduleEntry -->

| Key | Holds |
|---|---|
| `after` | how long after the node is loaded with the entry the act is due, on the node's clock: `0s` to `720h`; needed |
| `act` | the operation id of the act |
| `body` | the act's request body, an object |

A `schedule` is what the node does to itself: the entries are loaded into the node before anything is sent to it, by the
harness after `require` (which reads the capture, not the node) and before the first step, and by `tyto serve --scenario`
when it starts, and fall due on the node's clock, so one that is advanced
or rescaled moves them. An entry with `after: 0s` is made at once, in file order, before the first step or request. The
body fills its placeholders as a step's does, from `{root}`, the roles and `with`, with the machine's own values over the
scenario's; `{$<name>}` and `{item}` are refused, since nothing has been saved. The schedule belongs to the scenario, not
to a machine: a machine's `machines` entry changes the `start` and the parameters, not the entries. It may not name
`clock-advance`, `schedule-add`, `schedule-clear` or `restore`, and holds the bounds of the operator's
[schedule](../guides/operator.md#schedule-an-act): the act and body must be ones the API takes, and the `schedule-add` that
holds the entry, its body filled, at most 4 KiB, all of which `roost check` judges as it judges an operator step (a
wait past the bound is refused in the words of a body
the API refuses). An act that needs a capability (`desync-arm`,
`desync-clear`, `update-expect`, `update-expect-clear`, `update-refuse`, `update-refuse-clear`, `update-stall`,
`update-stall-clear`) needs it in `needs`,
whether a step names it, an entry, or the
`schedule-add` step that holds it. A scenario with a `schedule` and no steps is a mock for `serve`: a run reports it as not
applicable.

A step has a `name`, which documents it and is never printed, and exactly one of the seven kinds. A step name is a plain
name, as a file name is, not a sentence. A machine whose platform tree has more than one bundle needs a `start`, in the
scenario or its `machines` entry: none is guessed, and the scenario fails on that machine without one.

<!-- keys roost.Step -->

| Key | Holds |
|---|---|
| `name` | its name |
| `session` | log in, send requests, log out on every way out |
| `request` | a session of one request, written short: a `login` and the members of a request, see below |
| `client` | run a client tool |
| `ipmi` | send one command over IPMI over LAN |
| `operator` | act on the machine |
| `wait` | poll until a check holds |
| `bundle` | move the machine to another bundle of its tree |

<!-- keys roost.OneRequest -->

| Key | Holds |
|---|---|
| `login` | `admin`, or `{user, password}`, as in a `session` |
| `method` | as of a request below |
| `path` | as of a request below |
| `body` | as of a request below |
| `match` | as of a request below |
| `expect` | as of a request below; a check's name may stand in its place |
| `save` | as of a request below |
| `each` | as of a request below |

A `request` step is read as the `session` of that login that holds that one request, and no other: `{request: {login:
admin, method: GET, path: "{system}"}}` is `{session: {login: admin, requests: [{method: GET, path: "{system}"}]}}`. The
step keeps its `name`, and a step has `request` or `session`, never both. A `require` is a `wait`, so it has no `request`.

<!-- keys roost.Session -->

| Key | Holds |
|---|---|
| `login` | `admin`, or `{user, password}` |
| `requests` | the requests, in order |

<!-- keys roost.Request -->

| Key | Holds |
|---|---|
| `method` | `GET`, `POST`, `PATCH`, `PUT` or `DELETE` |
| `path` | the path, placeholders allowed, with one query after it if the request needs one, as `/redfish/v1/Systems?$top=2` |
| `body` | a JSON body; written as `null`, `~` or nothing after the colon, it sends a JSON `null`, and left out, no body |
| `match` | send `If-Match` with the ETag last read: `true` for its own path, or a path |
| `expect` | what the answer must be |
| `save` | what it keeps of the answer |
| `each` | repeat it for each element of a saved list, as `{item}` |

A scenario's `checks` name expects once, for the steps that would write the same one again. Where an `expect` goes (a
request's, a client's, a `wait`'s), write a check's name in its place: `expect: up` is the check `up`, put there as it is
written, so `{system}`, `{item}` and `{$name}` in it resolve where it is used, and it is judged as an expect of the answer
it is put on. An operator's `expect` is a status, not a check, and takes no name. A name is the whole expect, and a check
is never a name. Nothing is evaluated. Reading refuses a name no check has, a check that no expect uses, an empty
`checks`, a check not named as a parameter is, and more than 64 checks or more than 16 KiB of their text.

<!-- keys roost.Each -->

| Key | Holds |
|---|---|
| `in` | the saved list |
| `pick` | the pointer to the string of each element that is the item; the element itself where none |

<!-- keys roost.Save -->

| Key | Holds |
|---|---|
| `name` | the name it is saved as |
| `at` | a JSON Pointer to keep the value at |
| `header` | a header to keep: `ETag`, `Location` or `X-Auth-Token` |
| `answer` | true: keep the answer whole |
| `length` | for an `ipmi` command, how many bytes to keep from the offset `at`; all from there without it |

<!-- keys roost.Expect -->

| Key | Holds |
|---|---|
| `outcome` | for a Redfish answer: `ok` (a 2xx), `refused` (a 4xx but 404) or `not-found` (404) |
| `status` | the HTTP status, 100 to 599, never written as 0; not with `outcome` |
| `exit` | for a client or a tool: `0`, `nonzero`, or any whole number from 1 to 255, written in decimal; the run's exit status must be it |
| `headers` | for a Redfish answer: the value each named header must have, text with placeholders, or `null` for a header it must not have |
| `at` | a test of the value at each pointer |
| `captured` | the body, and with `head`, the status and headers, must be the capture's |
| `excludes` | texts the body must not hold |
| `contains` | for a client or a tool: 1 to 64 texts of 1 to 256 bytes that its output must hold |
| `golden` | for a client or a tool: the name of a file under `goldens/` that its standard output must equal, apart from the white space around either |
| `code` | for an `ipmi` command: its completion code, `0x00` without it |
| `length` | for an `ipmi` command: how many bytes of data its answer has |
| `login` | for an `ipmi` step: `refused`, alone and with no command; its login must be refused |

A test in `at` is a scalar, `{equal: v}`, `{not: v}`, `{oneOf: [v, ...]}`, `{has: v}` or `{same: <saved name>}`. A scalar
stands for `{equal: scalar}`, and `{source: <row>}` for `{equal: {source: <row>}}`: a mapping with a `source` member is
always a source, and one with other members besides it is refused. A mapping that is none of these, an
object or a list written bare, and a mapping of two members are refused: an object or a list to compare with is written
`{equal: {...}}` or `{equal: [...]}`. Test words are a closed list, so that a word added later never changes what a
mapping written now means; inside a test a value is literal JSON, so a key that is a test word there is only a key. A
value is JSON, or `{source: <row>}`: a row of the operator status, whose value is JSON: text, or a list where the row is
one.
`{oneOf: {source: <row>}}` is a value that is one of the elements of a list row, and no other row is taken for a list.
`null` is the JSON null: a pointer the body lacks does not meet it.

A header name is a letter, then letters, digits and hyphens, at most 64, and names a header without regard to case; no
two names of one `headers` are one header. A value is a YAML string of printable ASCII, at most 256 bytes, with no space
at either end, which must be the header's whole value: the lines of a header sent more than once count as one, joined
with `, `. An empty string is a header sent with no value, and `null` a header not sent. A check of a request's path with
a query, such as `?$top=2`, is a check of that answer and no other: the query is sent as written, and the capture is
asked for that exact query.

`head` holds the status and head to the capture's but for `Date`, framing, and an ETag the node re-tags with a rewritten
body. The framing is `Content-Length`, `Transfer-Encoding` and the `close` of `Connection`, which the node writes for its
own answer. The ETag is left out of both sides where the answer's body is not the capture's, byte for byte but for
surrounding white space, since the node tags a body it rewrote afresh, or not at all. Names that differ only in case are
one header, their lines joined in the byte order of the names.

<!-- keys roost.Captured -->

| Key | Holds |
|---|---|
| `bytes` | equal to the capture at a path but for surrounding white space: `true` for its own path, or a path |
| `json` | equal as JSON, but for the pointers of `except` |
| `head` | `true`: the status and headers are the capture's too, as below; alone, of the request's own path |
| `except` | pointers to leave out |

<!-- keys roost.Client -->

| Key | Holds |
|---|---|
| `name` | a client the harness carries, as `gofish`, `bmclib` or `redfishtool`; exactly one of `name` and `tool` |
| `tool` | a tool of the roost, a file under `tools/`; exactly one of `name` and `tool` |
| `auth` | `basic`, `session` or `token` |
| `login` | the login, for `basic` or `session` |
| `token` | the token, for `token`; a session token a request saved is given here, never in `args` |
| `args` | its arguments, 1 to 32, each at most 256 bytes with no control byte, no `://` and no session token saved by `save`; for a `name` client, options only from `-1 -E -F -I -L -M -P -a -i -l -m` (those are `redfishtool`'s), and for a `tool` client any dash-led argument, since the roost wrote the tool's template too |
| `data` | a JSON body the client is given as `-d` |
| `expect` | what the run must come to |
| `save` | what it keeps |

<!-- keys roost.IPMI -->

| Key | Holds |
|---|---|
| `login` | `admin`, or `{user, password}`, of at most 16 and 20 bytes |
| `level` | the privilege level of the session: `callback`, `user`, `operator` or `administrator`, the default |
| `suite` | the id of the session's cipher suite, one that tyto serves; 17 without it |
| `netFn` | the command's network function, an even number from 0x00 to 0x3e |
| `command` | the command's number, 0x00 to 0xff |
| `data` | its data, up to 512 bytes |
| `expect` | what the answer must be: `code`, `length` and `at`, or `login` alone; a check's name may stand in its place |
| `save` | what it keeps of the answer's data |

An `ipmi` step sends one command in a session of its login, level and suite, and needs `ipmi` in the scenario's `needs`.
`netFn`, `command`, `suite`, `code` and `length` are numbers in decimal digits with no leading zero, or `0x` and
hexadecimal digits; no other form is taken. Bytes are a quoted string of hexadecimal digits, two for each, with
placeholders: `"05{$flags}00"`. The value of a placeholder there is a string of whole bytes written so too. A number, a
truth value, a list, a role or other text is refused, a parameter's as the scenario is read, on any machine, and a saved
one's by the step, which fails as `substitution`. In `at` a key is an
offset into the data of the answer, in decimal, and 0 is the first byte after the completion code. A test is of as many
bytes as it writes: the bytes alone, `{equal: bytes}`, `{not: bytes}`, `{oneOf: [bytes, ...]}` or `{same: <saved name>}`. A
`mask` beside one, of as many bytes, says which bits of each byte count: `{mask: "e0", equal: "a0"}`. Bytes that the answer
does not have meet no test, `not` included. A `save` keeps the bytes from the offset `at`, as a string of lower-case
digits; one past the `length` that the step expects is refused.

The session is opened by the first step that uses it, and kept for the `ipmi` steps that follow each other and name the
same login, level and suite; one that itself ends the session or sets its level does so for those after it. A step of any
other kind closes it, as does the end of the run, and each poll of a `wait` opens its own. An `ipmi` step with
`expect: {login: refused}` always logs in afresh. A login refused is one whose user, password, level or suite the node does
not take, by the status codes that IPMI gives those refusals. A node that answers with any other refusal, as one whose
session table is full does, fails the step as `session`, and one that does not answer as `transport`.

An act is any write of the operator API but the restore, named by its operation id: the path below `/admin/v1/` with
`/` as `-`, as `machine-button`, `machine-os`, `clock-advance`, `controller-reset`, `protocol-faults-add` or `pins-set`.
The operator API's reference document lists them with the members each body takes. The body is an object of the members
the act takes, and its strings may hold placeholders, a string that is exactly one taking the value's own JSON type. A
scenario reads whatever act it names; `roost check` then holds each operator step, for each machine that runs the
scenario, or once for a scenario no machine runs, to the API as a node serves it. The step is refused, with the file and
the step's index (from 0), when the act is none, when the body is one the act refuses, when the body as the machine's
values encode it is over 64 KiB, or when `expect` names a status the API does not document for the act. A body is judged
by its values when every value is known, and by the names of its members alone when one is not: a value saved by an
earlier step, or a role in a scenario no machine runs, which is checked with its own parameters and no roles.

An operator step with no `expect` must be carried out: the act answers its success status, any 2xx. With `expect`, it
must answer exactly that status, so a refusal is expected as `expect: {status: 400}` or `{status: 409}`.

<!-- keys roost.Operator -->

| Key | Holds |
|---|---|
| `act` | the operation id of the act |
| `body` | the act's request body, an object |
| `expect` | the status the act must answer |

<!-- keys roost.OperatorExpect -->

| Key | Holds |
|---|---|
| `status` | the HTTP status, 100 to 599, from those the API documents for the act |

<!-- keys roost.Wait -->

| Key | Holds |
|---|---|
| `request` | a plain GET to poll |
| `operatorStatus` | true: poll the operator status instead |
| `ipmi` | a command over IPMI to poll instead, with no `expect` and no `save` of its own |
| `expect` | what must hold |
| `polls` | at most this many polls, 1 to 1024 |
| `every` | how far the clock moves after a failed poll; on a node whose host is a virtual machine, whose clock is real, the longest the poll waits for the machine to come to rest; needed for more than one poll, all of them within a day |
| `retry` | how many times, 0 to 16, the step before the wait is made again where the polls run out, the polls then begun again; 0 without it. Not in a `require`, and not after a wait or a `clock-advance`, which made again would take the rounds past a day; all the rounds within a day |

`retry` is a client's answer to a controller that takes a request and drops it, as one may drop a power change while a
forced off is still under way: the step is made again and judged again as it was the first time, a failure of it
reported at its own place, and the wait fails with `wait bound` only once the last round's polls have run out.

A scenario is refused when it is not valid on its own, and by the whole-roost check when it names a role no family has,
a machine the roost does not have, a bundle or switch a machine that would run it lacks, or a tool the roost does not
have, or uses a tool in a way its file does not allow.

## Tools: `tools/*.yaml`

`kind: Tool`. A tool is a program the roost brings to be tested against the machines it models: a file `tools/<name>.yaml`
says how it is built or found, how one run is made, and what it writes. A client step of a scenario names it with `tool:`
where a built-in client has `name:`. `tools/<name>/` is an optional source directory the build copies; it may hold any
files (dotfiles are files like the rest there), but no link and no special file. A directory under `tools/` that no
`build` copies is refused, one of a `prebuilt` tool's name included. A tool file's name is at most 64 bytes, as a client
step's `tool` is.

`roost check` reads every tool file and walks the source directories within the limits above. It never runs a build.

```yaml
apiVersion: tyto/v1
kind: Tool
build:
  src: probe                  # optional: the directory under tools/ copied as {src}
  steps:                      # each an argv, run in order in {src}
    - [go, build, -trimpath, -o, "{install}/probe", .]
  exe: probe                  # the executable under {install}
  timeout: 5m
run:
  argv: ["{auth}", -k, --url, "{url}", "{args}"]
  auth:
    basic: [--login-file, "{login-file}", --auth, basic]
    session: [--login-file, "{login-file}", --auth, session]
    token: [--token-file, "{token-file}"]
  env: {LC_ALL: C}
  timeout: 1m
output: json
```

<!-- keys roost.Tool -->

| Key | Holds |
|---|---|
| `build` | how the tool is built from sources, into tyto's cache; exactly one of `build` and `prebuilt` |
| `prebuilt` | a tool already installed on the machine that runs the roost |
| `run` | how one run is made |
| `output` | `json`: standard output is one JSON document; `text`: bytes |

<!-- keys roost.ToolBuild -->

| Key | Holds |
|---|---|
| `src` | a directory under `tools/`, copied fresh for each build; by default the tool's own directory if it has one, else none; a directory it names must be there |
| `steps` | the commands, 1 to 16, each an argv whose first element is looked up on the build's `PATH` |
| `exe` | the executable: a clean relative path under `{install}` |
| `timeout` | the whole build's bound, up to 1 hour; 15 minutes if absent |

<!-- keys roost.ToolPrebuilt -->

| Key | Holds |
|---|---|
| `path` | the executable: an absolute, clean path |
| `sha256` | its SHA-256, 64 lower-case hex digits, checked before the runner uses it |

<!-- keys roost.ToolRun -->

| Key | Holds |
|---|---|
| `argv` | the arguments after the executable, with placeholders |
| `auth` | by `basic`, `session` or `token`, the arguments `{auth}` stands for; at least one |
| `env` | variables set beside the fixed ones: names of `[A-Z_][A-Z0-9_]{0,63}`, values with placeholders |
| `timeout` | one run's bound, up to 15 minutes; 2 minutes if absent |

A tool step may use only an `auth` the tool's `run.auth` has, and only gives `data` where `run.argv` has `{data}`.

A run builds a `build` tool into the user's cache, once for each hash of its file and its sources, or into a temp
directory where the cache cannot be written, within the build's own `timeout`. A tool whose file is not a valid tool, one
that fails to build, and a `prebuilt` one whose file does not match its hash fail the scenarios that run it; a tool the
roost does not define is unavailable.

### Placeholders

The set is closed. A placeholder outside it or outside its place, and a brace that is no placeholder, is refused.

| Placeholder | Where | Value |
|---|---|---|
| `{args}` | `run.argv`, a whole argument, exactly once | the step's `args`, spliced as separate arguments |
| `{auth}` | `run.argv`, a whole argument, exactly once | the `run.auth` fragment for the step's `auth` |
| `{data}` | `run.argv`, a whole argument, at most once | the step's `data`, encoded as JSON; a step with `data` needs it |
| `{addr}` | `run.argv` and `run.env` | the node's Redfish `host:port` |
| `{url}` | the same | `https://` and the address |
| `{install}` | `build.steps`; `run.argv` and `run.env` of a `build` tool | the installed directory |
| `{src}` | `build.steps` | the copied source directory |
| `{login-file}` | `run.auth.basic` and `run.auth.session` | a file of mode 0600 holding `{"user": ..., "password": ...}` |
| `{token-file}` | `run.auth.token` | a file of mode 0600 holding the token's bytes |

A credential reaches a tool only through those files, never its arguments or environment: there is no `{user}`,
`{password}` or `{token}`. A text of a tool holds no control byte.

### What a tool step may check

A `tool` step is refused by `roost check` when it names a tool the roost does not have, or checks or keeps what the tool's
`output` cannot give:

| Check | `json` | `text` |
|---|---|---|
| `exit`, `contains`, `excludes`, `golden` | yes | yes |
| `at` | yes, on standard output as JSON | no |
| `captured` | `json` or `bytes` | `bytes` only |
| `status`, `outcome`, `headers` | no: a tool reports no Redfish status | no |
| `save` | `at` or `answer` | no |

### Goldens: `goldens/<name>`

A golden is a file of the expected standard output of a client or tool step, named by the step's `golden` check. Its name
is an id of the layout: a letter or digit, then letters, digits, `.`, `_` and `-`, at most 128 bytes, with no extension
implied. The step passes when its output equals the file byte for byte once the white space around each is trimmed;
nothing inside is normalised, and the file is parsed as nothing. A mismatch fails the step with the check's index and the
golden's name, and never quotes either side. Output the harness cut short fails as `bound exceeded` and is never compared.

`roost check` refuses a scenario that names a golden the directory lacks, a golden over 4 MiB, more than 256 goldens,
more than 64 MiB of them in all, and an entry that is no regular file of one link and such a name (a dotfile is
skipped). It reads no golden's bytes. A golden no scenario names is taken. The count and the total are held by
`roost check` alone: a run reads each golden again, under the 4 MiB cap of one, and a golden over it fails the step as
`bound exceeded`, as a golden that has gone or is no regular file fails it as a mismatch.

## `roost check`

`tyto roost check [DIR]` checks the roost at DIR, the working directory by default, as `serve` would at a node's start.
It reads nothing outside the layout, and of `captures/` only the sanitized captures a set names: one at a time, all of
them within one budget of bytes, twice the bound serve reads one capture within. In order, it:

1. opens the roost: the marker and the layout;
2. loads every family over its baseline;
3. reads every sanitizer rule file with `base`, then each family's list together;
4. loads every platform tree for each of its bundles;
5. reads every machine: its family and its platform tree must be there;
6. reads every tool, and walks the sources it names, running nothing;
7. lists the goldens, holding each to its limits;
8. reads every scenario against the families, the machines, the tools and the goldens;
9. holds every capture every set lists to the roost, and the key of each set of the exposed controller to its family;
10. admits each start as a node would: each platform tree at each bundle on its exposing set's primary capture, a machine
   with the switches the capture turns on or a sanitized capture of the roost, each bundle a scenario starts a machine of
   the tree on, with the switches its capture there turns on, and each capture a set lists beside its primary, on the
   first bundle that takes it, held as a start of it is, so that a node can model whichever capture of a set it serves;
11. holds each operator step and each entry of each schedule of each scenario to the operator API, as described under the
    operator step above.

### How a start is admitted

Step 10 holds the capture each start serves to the tree that models it, as `tyto serve --platform` does:

- The capture's family is the topology's family of the exposed controller.
- With an `image` key rule in the family, the image's name, cut into its parts, equals the set's `key.image` in every
  part: the `line` and `channel` the pattern names, and the `version`. A family with no image rule keys at most one set
  of the exposed controller by its own capture.
- Each unexposed controller that answered in the capture has a level in its entry's `levels`. Each entry of
  `levels` has a `key.relays` rule in the family, and a controller that answered shows that level as the version its
  rule's pattern cuts.
- Each exposed controller whose set the bundle selects answered in the capture.
- The family's profile relays only controllers its `fingerprint` marks, never `bmc`, and every controller that answered
  a relayed resource. Every join goes to a relayed controller, and every relayed controller has a join from an exposed
  one, but for one the tree's topology does not hold and the capture shows no trace of: the machine has none, and the
  node serves none. A trace is an answer, a failure at a path that names the controller, or a link there that nothing
  answered; a path names it where it is the member the family's key reads its level from, or a segment holds the
  `nameContains` mark of its fingerprint. A join with readiness `host-boot-complete` needs its `from` controller to power
  a computer with a boot progress.
- A capture shows the tags of its entry: a sanitized capture the host off where `hostPower` is `off` and on where it is
  not, and, where its `capture.json` records states, exactly the entry's `states`, and, where both it and the entry name
  a unit, the same `unit`. A capture that records its host's power as changed over its run is the primary's alone.
- Every write form but `precondition` and `annotated` has an answer, from the baseline or the family; its profile holds
  no negative limit, and no `connections` trigger of the exposing set's `surface-life` waits for as many connections as
  the listener's cap, the profile's `conns` or its default raised to at most 65536, nor a `sessions` one for as many as
  the session cap of the profile's `ipmi`, which it could never see.

A refusal there prints `<place> is refused: <reason>`. The place is the start's machine file, or
`platforms/<tree>/bundles/<bundle>.yaml with the capture <name>` for a start of a sanitized capture the platform cannot
model, or `platforms/<tree>` for a refusal of the tree's captures, key, joins or `users` of IPMI, or the set file whose capture is
sanitized or declares defects, for a refusal of that capture or of what it declares, or of its tags; a reason may be
followed by a finer one. The platform cannot model a capture for a stated row, named as `row <n> of
controllers/<controller>/<level>.yaml` by its index in the set's `stated`, and how it is refused, such as `matches no
captured place`; for the stated rows of the bundle over a bound together, naming which: `the stated rows are more than
the bound`, `are tried at more paths and pointers than the bound` or `bind more places than the bound`; for a word of the
hardware the machine does not take; or, where nothing finer is known, for the step of the model that refused it, such
as `the machine does not start at the state the capture shows`.

A sanitized capture the checkout does not hold is no refusal: the check lists the set that names it on standard output,
as `<file> names a capture this checkout does not hold`, checks the rest, and exits 0 if nothing else fails. Serve
refuses it.

The reasons:

| Reason | Exit |
|---|---|
| the roost's families do not load | 4 |
| the platform tree does not load | 4 |
| the capture it names is missing or refused | 4 |
| a capture the platform tree lists does not hold | 4 |
| the capture is not the one the tree's sets are keyed by | 4 |
| a capture's tags do not hold | 4 |
| the capture holds no answer of a controller whose set the tree selects | 4 |
| the capture's family is not among the profiles | 4 |
| the family's profile relays a controller the node does not serve, or none the capture relays | 4 |
| a join's readiness needs a host that boots | 4 |
| the family's profile has a negative limit, or a surface trigger or load step waits for more connections or sessions than it allows | 4 |
| the family's profile gives no form for a write the node must answer | 4 |
| the platform cannot model the capture | 4 |
| the tree's bundles that serve IPMI differ in the ipmi.users of their family | 4 |

### Output and exit codes

A roost that passes is named first on standard output, by its content digest, and the revision label beside it when one
is given:

```
$ tyto roost check --roost-revision v1.4-2-g9c1d site
roost sha256:5f0c...e1 revision v1.4-2-g9c1d
```

The digest is the SHA-256, in hex, of the roost's tracked content: `roost.yaml`, and every file and link under
`families`, `goldens`, `machines`, `platforms`, `sanitizer`, `scenarios` and `tools`. Names that start with `.` are left
out, as the layout skips them, but within a tool's source directory, whose build copies them. Each file counts by its
name below the roost and its bytes, and each link by its name and the name it holds, never what it reaches. Names are
taken as the bytes they are, in any encoding. They are taken in a fixed order: `roost.yaml`, then the kinds' directories
in the order above, each directory's entries in the byte order of their names. A file's mode counts for nothing, but for
the owner's exec bit of a file under `tools/<tool>/`, which the tool's build keeps; a directory with nothing in it and
the roost's own place count for nothing either. `captures/`, the `.gitignore` and
anything else beside the layout are not tracked content, so a capture changes no digest. The same digest is computed
by `tyto serve --roost`, whose status reports it as `roostDigest`, and by the scenario runner of `make scenarios` and
`make gate`, whose reports name it; [bounds.md](../bounds.md#the-roosts-digest) gives its bounds.

A sanitized capture a node serves is named by a digest of its own: `sha256:` and the SHA-256, in hex, of the sorted
lines `<path> NUL <SHA-256 of the file, hex> LF`, one for each file of the capture. That is the form of its sanitize
report's `outputSha256`, which covers the capture alone for a sanitize that wrote no trace and no metrics beside it: so a
capture as such a sanitize wrote it has its report's digest, and one sanitized with a trace or metrics output does not.
It is taken from the capture as it stands, not read from the report, so it also names a capture `tyto capture tag`
changed since. `tyto serve` takes each capture's digest once in a node's life, and reports each capture the node has
served, the one it started on and each a move of bundle took it to, in its status's `captures`, by `name` and
`digest`; the scenario runner names those its nodes served after its results. `roost check` takes no capture digest.
[bounds.md](../bounds.md#a-captures-digest) gives its bounds.

`--roost-revision`, or `TYTO_ROOST_REVISION`, is an opaque label shown beside the digest: at most 128 bytes of
printable ASCII with no space, none when empty. tyto reads nothing into it and runs no version control: the make targets
fill it from `git describe` of the roost, where the roost is the top of a git work tree of its own, and leave it empty
elsewhere; `ROOST_REVISION=<label>` gives another. Status reports it as `roostRevision`.

`roost check` stops at the first refusal and prints one line naming the place and the reason:

```
$ tyto roost check site
tyto roost check: machines/unit2.yaml is a machine of a platform tree that no set of the tree names
$ echo $?
4
```

| Exit | Meaning |
|---|---|
| 0 | the roost passed |
| 2 | usage: a bad argument or revision label, or a directory that is not there or cannot be used |
| 4 | the roost is refused |
| 5 | an internal error |
