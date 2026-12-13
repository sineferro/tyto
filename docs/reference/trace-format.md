# Trace format

The recording relay (`tyto record`) writes a trace: one line per exchange between a client and a BMC, and the bodies it
kept. The format is version `1` (`trace.Format`). The package `internal/format/trace` writes and reads it; this page
describes what that package accepts.

A raw trace holds real paths, query strings and header values, and is marked. Sanitizing writes a separate output that
carries the sanitizer's stamp in the opening record.

## Layout

A trace directory holds:

- `trace.jsonl`: the trace itself (`trace.File`), JSON Lines, one record per line, each ending in a newline.
- `bodies/`: sidecar files for stored bodies, named `<seq>.req` or `<seq>.resp`, and for a part of a multipart body,
  `<seq>.req.<n>` or `<seq>.resp.<n>`. `seq` and `n` are positive decimal numbers with no leading zero.
- `UNSANITIZED`, while the directory is raw.

Records:

1. The **opening record**, exactly one, first.
2. After it, **exchange**, **role** and **gap** records in any order, then at most one **stop** record, last. Nothing
   may follow the stop.
3. An **exchange record** is one per request, in the order the requests completed. A line's `seq` and `t` are taken
   when its request arrives, so lines need not come in `seq` order. A `seq` appears at most once.
4. A **role record**, at most one: `{"role": "..."}`, the RoleId of the account the client authenticated as, one to 64
   bytes with no control characters. The value `unknown` (`trace.RoleUnknown`) means the run could not read it.
5. A **gap record** `{"gap": {"lost", "from", "to"}}`: a run of `lost` lines the writer could not write, with the first
   and last of their times. `lost` is at least 1.
6. The **stop record** `{"stop": {"t", "cut", "cutMore"}}`: `t` is seconds since the start, `cut` lists the seqs of
   requests in flight that the drain cut, at most 512, and `cutMore` counts those past them. A trace without one died
   rather than stopped.

## Opening record

| Key | Meaning |
|---|---|
| `format` | `1` |
| `proxy` | The tool and its version |
| `mode` | `local` or `service` |
| `label` | The run's label, valid UTF-8 |
| `start` | The start time, UTC, RFC 3339 |
| `downstreamSha256` | SHA-256 of the certificate the relay presented, hex, lower case; may be empty |
| `upstream` | The BMC the relay forwarded to |
| `intent` | What the operator declared with `--intent`: `read-only` or `write`. `record` always writes it |
| `sanitized` | The sanitizer's stamp, written last and only by a run that exited 0; see below |

The stamp holds `sanitizer` (its name and version), `rules` (up to 64 rule files, each `name`, `version`, `sha256`),
`output` (the hash of the output with the stamp left out) and `report` (the hash of the report).

## Exchange record

| Key | Meaning |
|---|---|
| `seq`, `t` | Arrival order, from 1, and seconds since the start |
| `label`, `conn` | The run's label and the connection the request came on |
| `method`, `path`, `rawPath`, `rawQuery` | The request. `path` templates identifying segments as `{idN}`; raw forms as sent |
| `query` | A parameter is `[name]`, or `[name, value]` for `$expand`, `$select`, `$top`, `$skip` and `only` |
| `auth` | How the request authenticated: `none`, `basic` or `session` |
| `reqHeaders` | `ifMatch`, `ifNoneMatch`, `odataVersion` are flags; `contentType` is a value, omitted when absent |
| `reqHeaderList`, `respHeaderList` | Every header, as `[name, value]` pairs, in order |
| `respHeaders` | `etag` is a flag; `location` (as a templated path) and `retryAfter` are values, omitted when absent |
| `interim` | The 1xx answers before the final one: `status` and `headers` each; at most 8 |
| `trailers` | Trailer fields, as header pairs |
| `reqBody`, `respBody` | The body record, below; omitted when there was none |
| `reqBytes`, `respBytes` | Bytes on the wire; the response count includes framing |
| `status` | A number from 100 to 999, or a string naming a failure |
| `ttfb_ms`, `dur_ms`, `proxy_ms` | Upstream time to first byte and duration; time until the relay began forwarding |
| `absIds` | A count of link members in the response body (`@odata.id`, `TaskMonitor`, next, navigation) that name an authority |
| `rewrites` | A count of `Location` headers whose authority the relay rewrote to its own |
| `taskOf` | The seq of the request that created the task this one polls; omitted when none |
| `origin` | `proxy` for a request the relay sent itself; omitted for a client's |

A failure `status` is one of `refused`, `reset`, `timeout`, `tls`, `tls-pin`, `malformed`, `refused-policy`,
`refused-relay`, `refused-auth-limit` and `refused-request`.

### Bytes that are not text

A value that is valid UTF-8 is a JSON string. Any other is `{"base64": "..."}`, in standard padded base64 and only when
the bytes are not valid UTF-8. So no byte is lost to JSON and every value has exactly one form.

### Body record

| Key | Meaning |
|---|---|
| `len`, `sha256` | The body's full length and hash, hex, lower case |
| `type` | Its content type |
| `file`, `stored`, `truncated` | The sidecar, how many of `len` bytes it holds, and whether a cap cut it |
| `reason` | Why it was not stored: `upload` (an upload target), `size` (over 1 MiB), `error` (no sidecar could be made) |
| `parts` | For a multipart body not stored whole: each part's `headers`, `len`, `sha256`, and its `file` or `reason` |

A body with no sidecar and no `reason` has `len` 0. `file` is exactly `bodies/<seq>.req` or `.resp`
for its line and side, and `truncated` is true exactly when `stored` is less than `len`. A request body cut short in
transit has the `len` it declared and the `sha256` of what arrived.

## What a reader guarantees

- **A line is accepted only if it is exactly what the writer would write for it:** compact, in field order, with
  the required lists (`query`, the header lists, a body part's headers, an interim answer's headers) present as `[]` and
  not `null`. `interim`, `trailers` and `parts` are omitted when empty.
  Unknown keys, trailing data and a second form of the same value are refused.
- **A refusal never quotes the bytes.** It names the line number and the rule broken in a fixed vocabulary, and wraps
  `ErrMalformed` or, when a bound was hit, `ErrOver`. A last line with no newline returns the lines before it with
  `ErrPartial`.

## Bounds

| Bound | Value |
|---|---|
| One line, newline included | 32 MiB (`MaxLine`) |
| Entries in one header list, or one query | 512 (`MaxFields`, `MaxParams`) |
| Parts of one body | 64 (`MaxParts`) |
| Interim answers on one line | 8 (`MaxInterim`) |
| Seqs a stop record names | 512 (`MaxCut`) |
| Rule files in a stamp | 64 (`MaxRuleFiles`) |
| A stored body or part | 1 MiB; over it, only counted |

A reader also takes limits on the lines after the opening record, the bytes in all, and the memory the decoded lines
would hold (`Limits`). Past any of them it stops with `ErrOver`. `DefaultLimits` (10 million lines, 16 GiB, 1 TiB of
cost) are for tools that stream a trace; `RunLimits` (about a million lines, 4 GiB, 256 MiB of cost) bound what a
recording run writes, so every tool that holds a trace whole can read it.

## The marker

A raw trace directory carries an `UNSANITIZED` file. How it is written and removed is in
[the data path](../data-path.md). A trace output the sanitizer wrote is stamped (the `sanitized` key of the opening
record), and only a stamped, unchanged output can have its marker removed.
