# Capture format

`tyto capture` writes a capture directory: every request it sent to a BMC's Redfish service, every answer, and what
it made of them. The format is version `1` (`capdir.Format`). The package `internal/format/capdir` writes and reads
it, and `capture/journal` its journal; this page describes what they accept. For where a capture goes and how it is
sanitized, see [the data path](../data-path.md). For the report that comes with a sanitized capture, see
[the sanitize report](sanitize-report.md). For the bounds a reader holds a capture to, see [bounds](../bounds.md).

The examples come from a run on tyto's synthetic test machine, served on loopback by `tyto serve`. No real BMC is
involved.

## Layout

A capture directory holds, in the order a run writes them:

```
UNSANITIZED       the marker, while the capture is raw
capture.json      the run's metadata
requests.jsonl    one line per request sent
bodies/           one file per answer body kept
links.jsonl       one line per link the crawl met
probes.jsonl      one line per catalogue probe
volatile.json     what the second pass found
journal           while the capture can still be resumed
```

Nothing else belongs in it. Every file is a regular file with one link, and none is a symlink. Every file is written
with mode 0600, inside a directory of mode 0700.

The directory never holds a credential, not even when raw. The run redacts its credentials wherever they would
appear. A redacted value is written `<redacted:N>`, where `N` is its length in bytes:

```json
"reqHeaders": [["Host", "127.0.0.1:18443"], ["X-Auth-Token", "<redacted:32>"]]
```

## Raw and sanitized

A raw capture holds the BMC's real names, addresses, serials and secrets, and carries the marker. A sanitized capture
has the same files without the marker and without a `journal`. Its identifiers are replaced by pseudonyms, its log
entries are dropped unless `keep-logs` was set, and every changed body is hashed again in its line.

The marker is the first file a run writes, before any value from the BMC. It holds one JSON line of at most 4 KiB
(`marker.MaxLine`):

```json
{"unsanitized":1,"tool":"tyto capture v0.1.0-3f5cbab","format":1,"created":"2026-12-08T13:00:07Z"}
```

What looks for a marker counts any non-directory entry named `UNSANITIZED`, whatever it holds.

- `tyto serve` refuses a capture with a marker anywhere inside it, or in any directory above it, with exit 4.
- `tyto capture sanitize` reads only a marked input. It refuses one with no marker: "the input has no usable marker",
  exit 2.
- `tyto capture verify` neither looks for a marker nor removes one. It scans what it is given.

```console
$ tyto serve --replay raw --roost r --accounts accounts --addr 127.0.0.1:0 --admin-addr 127.0.0.1:0
tyto serve: the capture it names is missing or refused: the input carries the UNSANITIZED marker
$ tyto capture sanitize --in san --out o2 --key key
tyto capture sanitize: the input has no usable marker
```

## capture.json

One JSON object. The run writes it when it starts, then whole again when it ends.

<!-- members: capture. A test in package sanitize holds this list, and the names in each item, to capture.json's Go type. -->
- `format`: `1`.
- `tool`: the tool and its version.
- `start`, `end`: when the run started and ended, RFC 3339 in UTC.
- `target`: the BMC, as `--target` gave it.
- `platformId`: the run's `--label`.
- `role`: the controller's role, `--controller` (`bmc` by default).
- `note`: the operator's `--note`.
- `states`: the named states the capture shows, from `--state` or `tyto capture tag`: at most 8, each an id of lower-case
  words joined by hyphens of at most 64 characters, none twice. Left out when none were given. A roost that lists the
  capture holds its entry's `states` to exactly these.
- `unit`: the opaque label of the unit the capture is of, from `--unit` or `tyto capture tag`: a lower-case letter then
  at most 31 lower-case letters, digits and hyphens. Left out when none was given. A roost that lists the capture refuses
  an entry whose `unit` differs; with no unit on one side nothing is checked.
- `auth`: `session` or `basic`.
- `family`: the family the capture is read as: the run's `--family`, whose seeds were added, or one `tyto capture tag`
  recorded later in its place; empty when neither gave one. The tools read the capture as this family unless
  `tyto serve --family` names another.
- `tls`: the unit's certificate and connection: `version`, `cipher`, `leafSha256` (hex), `subject` and `issuer`.
- `hostState`: each system's `PowerState`, by its path, in `start` and in `end`. `changed` says whether the two
  differ. A map the run never read, because it stopped first, is left out, and so is `changed` unless both were read.
- `logout`: `ok`, `failed`, `timeout`, or `none`, with basic auth or when no session was made.
- `sessions`: the session collection at the `start` and at the `end`, each `count` (live sessions) and `own`
  (whether ours was among them). A snapshot the run never read is left out.
- `limits`: the settings the run used. Their names follow the flags, with `_ms` on durations: `interval_ms`,
  `timeout_ms`, `backoffBase_ms`, `backoffCap_ms`, `retries`, `errorRun`, `maxRequests`, `maxRuntime_ms`,
  `reloginWindow_ms`, `maxBody`, `logPages`, `logEntries`, `maxMembers`, `maxLinks`, `maxLinkBytes`, `latencyFactor`,
  `pass2Delay_ms`, `pass2Changes`, `healthFails`, `maxUnhealthy_ms` and `probeTimeout_ms`.
- `guards`: how often the load guards acted: `backoff` (back-off waits), `errors` (error runs that fired) and
  `latency` (sends held back by latency pacing).
- `caps`: one entry for each log entry collection reached, and for each other collection whose members were cut, in
  the order reached: `collection`, `pages`, `entries`, and `count`, the first page's `Members@odata.count` when it had
  one.
- `stop`: how the run ended, below.
- `exit`: the exit code the run gave.
- `probes`: `catalogue`, the probe catalogue's version (`1`), and `enabled`, whether the run could send probes.
- `pass2`: what the second pass fetched again: `default`, `all` or `none`.
- `skew`: the first parseable `Date` of the run less the local clock when its head was read, in `ms`, and the `seq` of
  that answer. Left out when no answer had one.
- `runs`: every run, once the capture has been resumed: `start`, `gap_ms` (time since the run before it last wrote its
  journal), `clockBack` (when the clock went backwards), `stop`, and `staleLogout`, how each DELETE of an earlier
  run's session went: `ok`, `failed`, `timeout` or `gone`.
<!-- end members -->

From the example run:

```json
"stop": "complete",
"exit": 0,
"probes": {"catalogue": 1, "enabled": true},
"pass2": "default",
"skew": {"ms": -880, "seq": 1}
```

### Stops

| `stop` | Exit | Meaning |
|---|---|---|
| `complete` | 0 | The crawl, the probes and the second pass are done |
| `max-requests` | 10 | The request cap was reached |
| `max-runtime` | 10 | The runtime cap was reached |
| `signal` | 10 | The run was interrupted |
| `write-error` | 10 | The output could not be written |
| `max-links` | 10 | The crawl's links passed `maxLinks` or `maxLinkBytes` |
| `max-log` | 10 | `requests.jsonl` reached 256 MiB (`capdir.MaxLines`) |
| `max-bodies` | 10 | The bodies would pass 2 GiB in total (`capdir.MaxBodies`) |
| `max-line` | 10 | An answer's head would take its line past 1 MiB (`capdir.MaxLine`) |
| `unreachable` | 3 | The BMC could not be reached before the login, or answered the login with neither a 2xx nor a refusal |
| `pin` | 3 | The leaf certificate was refused: not the one pinned, or not trusted |
| `auth` | 11 | The BMC refused the credentials: a login, only by a 401 or a 403, or by a 401 what the run had read before or every resource |
| `policy` | 4 | The safety guard refused a request |
| `unhealthy` | 10 | Health checks failed in a row |
| `unhealthy-time` | 10 | The BMC was unhealthy for too long in all |

A run that leaves a session behind exits 12, and its `stop` says why it ended. In a journal's run list, `killed`
marks a run that never wrote its stop.

## requests.jsonl

One JSON object a line, with `seq` rising from 1. A line is at most 1 MiB (`capdir.MaxLine`), its newline included. The
first line of the example, laid out here over several lines:

```json
{
  "seq": 1, "phase": "session", "method": "GET", "url": "/redfish/v1/", "from": "",
  "reqHeaders": [["Host", "127.0.0.1:18443"]],
  "status": 200, "reason": "OK",
  "respHeaders": [["Content-Type", "application/json"], ["Content-Length", "598"], ["ETag", "\"934e248320dd5068\""],
    ["Allow", "GET"], ["OData-Version", "4.0"], ["Date", "Tue, 08 Dec 2026 13:00:07 GMT"]],
  "body": {"file": "bodies/1.json", "len": 598,
    "sha256": "934e248320dd506866f1532d2a4b0b778469b8633d73747bf4494d376ab5f224"},
  "timing_ms": {"dns": 0, "connect": 0, "tls": 0, "ttfb": 0, "total": 1},
  "reused": false
}
```

- `seq`: the line's number.
- `phase`: what it was sent for: `session` (the login, the logout and the session collection), `host` (the host's
  power state), `crawl`, `probe`, `health` (the service root, read to learn whether the BMC is well, or after a 401
  the first resource read that needs the credentials, to learn whether the BMC still takes them) or `pass2`.
- `method`, `url`: the request as sent.
- `from`: the resource whose body linked to it; empty for a seed or a request the run made itself.
- `reqHeaders`, `respHeaders`: `[name, value]` pairs in wire order.
- `status`, `reason`: the status line; `0` and empty when no answer came.
- `rawReason`, `rawHeaders`: when the reason or a response header value was not valid UTF-8. Each invalid byte is
  written `\xNN` and a backslash `\\`. `rawReason` is `true`; `rawHeaders` lists the indexes of the escaped values.
  Both are left out otherwise.
- `body`: the body kept, below; left out when there was none.
- `timing_ms`: `dns`, `connect`, `tls`, `ttfb` and `total`, in milliseconds.
- `reused`: whether the request went on a connection already open.
- `resent`: `true` on the second send of a request whose reused connection failed before any byte of an answer, or gave
  a first line that is no status line. The login is never sent again so.
- `error`: a fixed description of what went wrong, such as `body over 67108864 bytes`, `reset`,
  `tls handshake failed`, or `untrusted` for a certificate the run did not verify. It never quotes the BMC's bytes.
  Left out when nothing went wrong.

### Bodies

Each body is kept in `bodies/<seq><ext>`. The extension follows the first `Content-Type`, parameters ignored:

- `.json` for `application/json` and `+json`;
- `.xml` for `application/xml`, `text/xml` and `+xml`;
- `.html` for `text/html`;
- `.txt` for `text/plain`;
- `.bin` for anything else, or no type.

The line's `body` holds `file`, `len` (bytes) and `sha256` (hex) of the file as written. A body that came gzip or
deflate coded is written decoded, and `coding` names the coding; the line's headers then name none. The sanitizer keeps
`coding`, and tyto serve sends such a body coded again in it, at the coder's default level, naming the coding and
framing the length it codes to. A body past `--max-body`, as read or as written with its redactions, is kept to that
many bytes, and the line's `error` says so, unless its reading ended in another error, which the line names instead.
Such a body may end within a redaction, as in `<reda`, or short of the cap where a secret may have begun. The cap holds
the body as first written, so one whose final form, its earlier echoes of a secret met later redacted too, would fit can
still be cut and say so.

## links.jsonl

One line per link the crawl met, in the order met:

```json
{"from":"/redfish/v1/","pointer":"/Systems/@odata.id","raw":"/redfish/v1/Systems","key":"/redfish/v1/Systems",
 "action":"fetched"}
{"from":"/redfish/v1/Systems/1","pointer":"/Actions/#ComputerSystem.Reset/target",
 "raw":"/redfish/v1/Systems/1/Actions/ComputerSystem.Reset","key":"/redfish/v1/Systems/1/Actions/ComputerSystem.Reset",
 "action":"skipped","rule":"action"}
```

Each link is one line on disk.

- `from`: the resource whose body held it.
- `pointer`: where in that body, as a JSON pointer.
- `raw`: the link as written; `key`: the form the crawl compares links by.
- `action`: `fetched`, `alias` (another spelling of a key already fetched), `fragment`, `external`, `skipped`,
  `capped`, or `unfetched` (queued, and the run stopped first).
- `rule`: why a skipped link was skipped: `action`, `sse`, `upload`, `attachment`, `image`, `uri`, `session`,
  `outside`, or `redacted` (it holds a redaction, so a resume could not know it). Only on a skipped link.

## probes.jsonl

One line per catalogue probe, in catalogue order: `select-id`, `top-skip`, `only`, `unknown-path`, `unknown-chassis`,
`no-credentials`, `invalid-token`, `root-no-credentials`, `root-if-none-match`, `sensors-expand-1`, `ports-expand-2`,
`processor-expand-3`.

```json
{"id":"select-id","target":"/redfish/v1/Systems","outcome":"sent","seq":130}
```

- `id`: the probe.
- `target`: the path it was aimed at.
- `outcome`: `sent`, `not-applicable` (the BMC offered nothing to aim it at), `unsent` (the run stopped first) or
  `interrupted` (a run was killed with it in flight).
- `seq`: its line in `requests.jsonl`. Present with `sent`, and only then.

## volatile.json

What the second pass found. Until the second pass is under way it is `{"complete":false,"resources":[]}`.

```json
{"complete": true, "resources": [{"url": "/redfish/v1/Managers/1", "first": 24, "second": 143, "compared": true,
  "status": 200, "changes": [], "capped": false, "etagChanged": false, "lengthChanged": false}]}
```

- `complete`: whether the pass finished.
- `resources`: each resource it fetched again, in pass order:
  - `url`;
  - `first` and `second`, its lines in the two passes;
  - `compared`, whether its bodies were compared;
  - `status`;
  - `reason`, why it was not compared;
  - `changes`, each `pointer` and `kind`, at most `pass2Changes` of them;
  - `capped`, whether changes were cut;
  - `etagChanged` and `lengthChanged`.

  The last four are left out when the bodies were not compared.

## journal

While a capture can still be resumed, its directory holds a `journal`: the state no line can rebuild. A resume reads
it; the run that completes the capture removes it. Sanitizing never carries it into the output, and the report counts
it under `ignored`.

The journal is one JSON object of at most 64 KiB (`journal.MaxBytes`). It holds:

- the last line written (`seq`) and when (`written`);
- the first run's settings, by flag name (`settings`);
- the counters a resume goes on from (`requests`, `runtime_ms`, `unhealthy_ms`, `backoffCount`, `errorRun`,
  `guards`);
- the session paths not yet deleted (`sessions`, at most 4, `journal.MaxSessions`) and how many were dropped from the
  list (`sessionsDropped`);
- the certificate and skew seen (`leafSha256`, `tls`, `skew`);
- the probes sent (`probes`, each `id` and `seq`), whether a second-pass line was written (`pass2`), the stop
  (`stop`), and the runs (`runs`).

It never holds a credential. To know the run's tokens again without holding them, it keeps:

- `scrubSalt`;
- `secrets`, for up to 8 tokens (`journal.MaxSecrets`), a digest of each of its forms, as `len` and `mac`;
- `hiddenSessions`, digests of the undeleted sessions whose paths hold a secret.

`secretsDropped` counts the tokens dropped from `secrets` to keep it bounded.

A run stopped with `--max-requests 20`, then resumed to the end:

```console
$ tyto capture --raw --out part --config cfg.yaml --target https://127.0.0.1:18443 --tls-fingerprint "$FP" \
    --label demo --family relayed --max-requests 20 --roost testing/roost
tyto capture: stopped: max-requests
$ ls part
bodies  capture.json  journal  links.jsonl  probes.jsonl  requests.jsonl  UNSANITIZED  volatile.json
$ tyto capture --resume part --raw --roost testing/roost --target https://127.0.0.1:18443 --tls-fingerprint "$FP" \
    --max-requests 50000
$ ls part
bodies  capture.json  links.jsonl  probes.jsonl  requests.jsonl  UNSANITIZED  volatile.json
```

The first run exits 10, the resume 0. The completed `capture.json` lists both runs under `runs`.

## What a reader refuses

The reader refuses anything the format does not allow, and its errors never quote what it read:

- a member that is unknown, missing, repeated, in another case or `null`;
- a time not in UTC;
- a `seq` that does not rise;
- a body that differs from its line's `len` or `sha256`;
- a symlink, or a file that is not a regular one;
- a file, line or body past its bound (see [bounds](../bounds.md)).

`tyto serve` refuses such a capture with exit 4, naming the rule it breaks and where: a file and line of the directory,
or a request by its `seq`:

```console
$ tyto serve --replay mal --accounts accounts --addr 127.0.0.1:0 --admin-addr 127.0.0.1:0
tyto serve: the capture it names is missing or refused: importer: the input is not in its format: a line breaks its file's format, at requests.jsonl line 3
```

`tyto capture verify` exits 2 on such an input, "the input is not an output it can scan", and exits 2 on a directory
that is neither a capture nor IPMI dumps, "--in is no capture directory or IPMI directory". It exits 1, naming each
place on standard error, when the residual scan finds what no waiver waives. What it holds to the report is in
[the sanitize report](sanitize-report.md#what-capture-verify-holds-to-the-report).

## How the format changes

A new member of `capture.json` is optional and has a stated default, its zero value. A `capture.json` written before
the member existed reads as one that wrote the default. Any other change raises the format: a required member, a
removed or renamed one, or a changed meaning.

Within a format, a newer reader reads an older writer's files, and an older reader refuses a newer writer's files,
since they hold a member it does not know. Across formats nothing reads: a reader takes the format it was built for
and no other.
