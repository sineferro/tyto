# Sanitize report

Every sanitize run writes a report: a JSON file of what it found, what it changed and what it ran with. A trace
output also carries a stamp, a short form of the report written into the trace itself. This page lists every member
of both. The run's stages (classify, plan, sweep, scan, report) are described in [the data path](../data-path.md).

A clean report is necessary before an output is shared, and it is not enough on its own: read it. The report names
places and counts and never an original value. Even so, keep it with its output.

## Where it is written

- `tyto capture sanitize --out DIR`: `DIR.sanitize-report.json`, beside `DIR`.
- `tyto capture sanitize` into a roost: beside the staging directory, then moved with a clean output to
  `captures/sanitized/<name>.sanitize-report.json`.
- `tyto capture`, when it sanitizes: as one of the two above, by whether `--out` was given.
- `tyto record sanitize --trace-out DIR`: `DIR.sanitize-report.json`; with no trace, the `--metrics-out` file's name
  and the same suffix.
- `tyto capture sanitize` or `tyto record sanitize` with `--report FILE`: `FILE`, a new path outside the input and
  the output. `tyto capture` has no `--report`.

The report is written with mode 0600. `tyto capture verify` looks for the report only at `<in>.sanitize-report.json`.

## Example

From `tyto capture sanitize --in raw --out san3 --key key --config scfg.yaml`, where `scfg.yaml` names a denylist that
holds a model name of the synthetic test machine. Two of the three findings are cut. The digests are illustrative:
they are not those of any shipped file.

```json
{
  "report": 2,
  "counts": {
    "classes": {
      "account": 1,
      "mac": 1,
      "name": 1,
      "serial": 2,
      "session": 1,
      "uuid": 1
    },
    "types": {
      "EthernetInterface": 1,
      "Manager": 4,
      "ManagerAccount": 1,
      "Processor": 2,
      "Session": 4,
      "SessionCollection": 3
    },
    "fallbacks": 0,
    "redacted": 0,
    "errorPages": 5
  },
  "drops": [],
  "droppedETags": [],
  "findings": [
    {
      "file": "bodies/5.json",
      "pointer": "/Model",
      "offset": 0,
      "matcher": "denylist",
      "kind": "scan",
      "sha256": "e2a1686bc5a2171634584f9099fe338bfaa33d70afd05b340772411216d8c5e4",
      "context": "\u003cmatch\u003e",
      "waived": false
    }
  ],
  "unusedWaivers": [],
  "rules": [
    {
      "name": "base",
      "version": 4,
      "sha256": "c494441c4dc1b31b6aa4723c5553134a185667e84e44387b0bde0cf594c736c7"
    }
  ],
  "outputSha256": "ea87f28b2643ef5c5edbc497fb8cde8d0514404be3eb0210915bdbf056588c62",
  "review": [
    {
      "file": "bodies/17.json",
      "pointer": "/MinPasswordLength"
    }
  ],
  "ignored": 0
}
```

The run exited 1, because three findings were not waived, and the output kept its `UNSANITIZED` marker. The JSON
encoder escapes `<` and `>`, so `\u003cmatch\u003e` is `<match>`.

## Members

A member path puts `.` between a member and its child, and `[]` after a list whose entries hold the members that
follow. The stage that fills a member is in parentheses. Every member is always present, and a list with no entries is
`[]`, never `null`.

<!-- members: report. A test in package sanitize holds this list to the report's Go type. -->
- `report` (report): the report's format, `2`.
- `counts`: the counts below.
- `counts.classes` (classify): for each identifier class, the number of distinct originals collected. The keys are
  classes: `serial`, `uuid`, `mac`, `ip`, `name`, `account`, `cert`, `freetext`, `timestamp`, `session`, `secret`. A
  class with none is absent.
- `counts.types` (sweep): for each schema type, how many values the run replaced in bodies of that type. A type that
  is not a plain name of letters, digits and `_` shows as `<match>`, and an original inside a name is hidden the same
  way.
- `counts.fallbacks` (classify): values that did not parse as their class and were taken as serials, each once.
- `counts.redacted` (sweep): credentials, query values and private keys redacted in place.
- `counts.errorPages` (sweep): small error pages swept as text: a 4xx or 5xx status, a text type or none, and at most
  4096 bytes.
- `drops` (sweep): the log entries the run dropped, each `{"url": ...}` once, with any original in the URL hidden.
  Without `keep-logs`, log entries are dropped.
- `droppedETags` (sweep): the answers whose `ETag` the run removed, each `{"url": ...}` once, hidden as in `drops`.
- `findings` (scan): what the residual scan found in the output. At most 1048576 (`maxFindings`); past it the run
  exits 2, "the input holds too many residual findings".
- `findings[].file`: the file, relative to the output: `capture.json`, `requests.jsonl`, `bodies/<seq>.json` and so
  on; `trace/...` or `metrics.prom` for a paired output.
- `findings[].pointer`: the JSON pointer in the file. A segment that is neither an array index nor a member name of
  the shipped DMTF vocabulary shows as `<match>`. When several places would show alike, the last hidden segment takes
  an ordinal: `<match>#2`. In `metrics.prom` it is the line, from 1, as `/3`.
- `findings[].offset`: where the match starts in the value, in bytes; in `metrics.prom`, in the line.
- `findings[].matcher`: what found it. For a scan finding, a shape (such as `mac`, `ipv4`, `ipv6`, `uuid`, `hex`,
  `base64` or `email`), `denylist`, or `credential`. Two shapes are credentials whatever they stand under: `crypt`, a
  password hash as crypt(5) writes one (its method `1`, `2`, `2a`, `2b`, `2x`, `2y`, `5`, `6`, `7`, `y` or `gy`
  between dollar signs, one or two fields, and a digest of 22 characters or more), and `jwt`, a JSON web token of
  three parts. A long part of either may be a `base64` finding too. A `credential` finding is a value in a capture's
  body or a trace's that no rule classes, under a member name, past array indexes, that is no annotation or
  action and does not end in `Status`, `Policy`, `Mode`, `State`, `Type`, `Required`, `Enabled`, `Support` or
  `Layout`; where that member, or a member it is under, reads as a credential's: case aside, it holds `password`,
  `passwd`, `pwd`, `passphrase`, `secret`, `token`, `community`, `credential`, `authorization` or `psk`, ends in
  `key`, `keys`, `cookie` or `cookies` with any digits after, or is `pass`, or its last word is `pass`, `pw` or
  `passcode`, with any digits after (`SmtpPass`, `bind_pw`; not `Compass`, `Bypass` nor `ByPass`), and it does not end
  as above. Where no capital or other character parts that word from the one before it, as in `bindpw` or `ADMINPW`,
  it counts only after one of `account`, `admin`, `administrator`, `auth`, `bind`, `bios`, `bmc`, `ftp`, `guest`,
  `http`, `https`, `ipmi`, `kvm`, `ldap`, `login`, `mail`, `operator`, `priv`, `proxy`, `radius`, `root`, `service`,
  `smtp`, `snmp`, `sql`, `ssh`, `supervisor`, `user`, `vnc`, `web` or `wifi`. A property name the DMTF schemas give,
  spelled as they spell it and not under `Attributes` or `Oem`, is base's to rule and reads as none; an enum value of
  the schemas is no property name. The value is a string of four letters or digits or more that is no redaction, or a
  whole number of four digits or more whose member name does not end in `Length`, `Count`, `Days`, `Seconds`,
  `Minutes`, `Timeout` or `Port`. Any rule, a keep or a review rule too, classes it. A string at `/Attributes/<name>`
  of a capture's `Bios` body is none when the attribute registry the body names gives that attribute `Type`
  `Enumeration` and lists the string, spelled exactly, as a `ValueName`: the registry of that `Id` the capture holds,
  else those the registry files' `Location`s give for the name. Copies list only what all of them list, in any order;
  a location where the capture holds no registry, or registries past the scan's bound, list none. Such a finding's
  context ends with why no registry exempted it: `no attribute registry found`, `registry lacks the attribute`,
  `registry types it <type>` (`Enumeration`, `String`, `Integer`, `Boolean`, `Password`, or `other` for any other),
  `value not listed`, `registry bound passed`, or `registry copies disagree` when the copies give different reasons.
  It never names the attribute, the value or the registry. A trace's bodies get no such exemption. A string there
  whose attribute the registry the body names gives `Type` `Password` is a credential whatever its name, as is one that
  registry does not give, or whose registry the capture, or the trace, does not hold, where any other gives it so:
  sanitize redacts it, and `tyto capture verify` or `tyto record verify`
  finds one left standing. The same value
  elsewhere is swept as a secret where it looks one: eight characters or more, two or more of lower case, upper case,
  digits and signs among them, and neither a word of the vocabulary nor plain words (`Administrator`, `Not Installed`).
  Any other, such as `Auto` or `0000`, is redacted elsewhere only where it is the whole string of a member whose name
  reads as a credential's. A number there but zero,
  and any string or number inside an array or an object there, is not redacted and is a finding. All this holds at
  `Attributes/<name>` of a `Bios` wherever it stands in a body, and of any object whose `AttributeRegistry` names a
  registry held; and a registry is known by its attributes, whatever its type. A registry
  cut short tells what it gives before the cut. With no such registry held, a name
  that says nothing tells nothing, and the value stays with no finding. A value in JSON that a string holds, two
  documents deep, is judged by its path in the document below the string's own, unless the string itself is found or a
  rule classes it. A string `Value` in an object whose `Name`, `Key` or `AttributeName`, these four with their first
  letter small or not, is a string that reads as a credential's name is one too, but for digits alone beside a name
  that measures or counts. No other text is read for a name and its value: a credential in free text
  (`snmp_password=...`, a log's message), in a command's arguments, or in a list beside its name, as in `MessageArgs`,
  is no finding unless its own shape is one or the run collected the same value elsewhere. In a schema or registry
  document only a password's value is one: an attribute's `CurrentValue` or `DefaultValue` string where its `Type` is
  `Password`. Its offset is 0, or where the value starts in the string that holds its document, and its context gives
  the value's length alone. A trace's bodies are read by the run's rules, and by base's alone in `tyto record
  verify`. A rule in the roost settles it, or a waiver that gives, beside its place, the member's `name` as the output
  spells it and the value's `length`: a value under another name, or of another length, that comes to stand at the
  place is not waived. For a kept finding, `kept-<class>`. For a notice, a word such as `encoded`, `not-json`,
  `registry`, `schema`, `embedded` or `field`. `registry` is a registry served outside the registries, or one served
  there that is not JSON to its end, so what it types past where it stops is unknown.
- `findings[].kind`: `scan`, something still found; `kept`, an original the output must hold where it stands, such as
  in a member name or a pointer; `notice`, a whole file or value the run left as it was. A collected original glued
  inside a longer token, a letter or digit right before or after it (a serial inside a longer name, a MAC's bare
  digits inside a host label, a password written against other text), is left as it stands and is a `kept` finding,
  matcher `kept-<class>`, at the string and the offset where it starts, the class as the sweep collected it
  (`kept-serial`, `kept-mac`, `kept-secret` and so on). One inside a longer JSON number is reported by the same rule.
  An identifier is reported where it is unlikely to stand there by chance: one of 8 characters or more, a letter and
  a digit among them, one of 16 digits or more, or a MAC, UUID or certificate fingerprint of 12 hex digits or more. A
  secret is reported unless it is an ordinary word, or shorter than 6 characters and of letters alone or of digits
  alone (`root`, `12`); `public`, `123456` and `pa55` are reported. At each offset the longest is reported, and none
  inside another that is. An address that a further hex digit continues is none. The same masking hides a glued
  original in `drops`, `droppedETags` and `counts.types`. An original glued in a TLS subject or issuer is reported at
  `capture.json` `/tls/subject` or `/tls/issuer`. Of one original, the first 64 places (`maxKeptOf`) are each a
  finding. The 65th is one finding that counts the rest, its context `and more places of the same original, counted
  in this finding`; the places after it are not listed. A waiver names a kept finding as any other: its `file`,
  `pointer`, `offset` and `matcher` (`kept-<class>`), and a waiver of the counted finding waives every place it
  counts.
- `findings[].sha256`: the SHA-256 of the place (file, pointer, offset, matcher and kind, joined by NUL bytes). It
  names the finding. It is never a hash of the value.
- `findings[].context`: up to 32 bytes (`window`) on each side of the match. The match, and every identifier shape,
  URL credential, query value and original near it, show as `<match>`. A `kept-secret` finding's context names the
  rules that classed the secret, as their files write them, at most four and then `and more`:
  `<match> classed by base/Password suffix, site/Token on Manager`. A secret no rule classed, such as a URL credential
  or a query value, reads `<match> classed by no rule`. Any other kept finding's context is `<match>`.
- `findings[].waived`: whether a waiver waived it. A waiver waives one finding at most.
- `unusedWaivers` (scan): the waivers no finding used, as the waiver file gave them.
- `unusedWaivers[].file`, `unusedWaivers[].pointer`, `unusedWaivers[].offset`, `unusedWaivers[].matcher`,
  `unusedWaivers[].length` and `unusedWaivers[].reason`: as in the waiver file.
- `unusedWaivers[].name`: never written. A credential waiver's member name stays in the waiver file, as a pointer
  shows no name the vocabulary does not.
- `rules` (report): the rule files the run applied, in order: `base` first, then each file named. At most 17
  (`maxRecorded`): base and the 16 files a run may name (`maxNamed` in `internal/rules`).
- `rules[].name`: the file's name: 1 to 64 bytes of `a-z`, `0-9`, `-` and `_`, not starting with `-` or `_`.
- `rules[].version`: the `version` the file declares, at least 1.
- `rules[].sha256`: the SHA-256 of the file's bytes, in lower-case hex.
- `outputSha256` (report): the hash of the output, defined below.
- `review` (scan): the places a `review` rule names, kept as they were, for a person to read before sharing.
- `review[].file` and `review[].pointer`: as for a finding.
- `ignored` (report): entries of the input the output does not carry: files outside the format, body files no line
  names, and a capture's `journal`. For an IPMI input, the files that are not dump files.
<!-- end members -->

### The output's hash

`outputSha256` is the SHA-256 of the sorted lines `<path> NUL <SHA-256 of the file, hex> LF`, one per regular file of
the output, paths relative to it. The root `UNSANITIZED` marker is left out when the output has no open finding, so
the hash still holds once the marker is gone. With open findings the marker is hashed in.

For a run with paired outputs, a trace's files are listed under `trace/` and a metrics file as `metrics.prom`. Every
trace file is hashed with its opening record's stamp left out.

To check it by hand, on a clean output:

```sh
cd san && find . -type f | sed 's|^\./||' | while read -r f; do
  printf '%s\0%s\n' "$f" "$(sha256sum "$f" | cut -d' ' -f1)"; done | LC_ALL=C sort | sha256sum
```

On macOS use `shasum -a 256` for `sha256sum`.

## What capture verify holds to the report

`tyto capture verify --in DIR` reads `DIR.sanitize-report.json` when it is there, for its `rules` alone.

- With no `--rules`, verify applies the files the report lists, after base, from the binary or from `--roost`'s
  `sanitizer/` directory.
- With `--rules`, the list must equal the report's, in order. A file left out, added or moved exits 2, naming it.
- Each named file's SHA-256 must equal the one the report lists. A file that differs exits 2, naming it.
- Base is never compared. It is the binary's own and cannot be named, and verify scans with the current base. An
  output made by an older tyto still verifies after an upgrade.
- With no report beside `--in`, verify says so on standard error and holds no file to a digest.

```console
$ tyto capture verify --in san4 --roost r --rules site
tyto capture verify: rule file more is left out of --rules, though the report lists it
$ tyto capture verify --in san4 --roost r --rules more,site
tyto capture verify: rule file more is not the one the report lists there
$ tyto capture verify --in san2 --roost r        # after site.yaml was edited
tyto capture verify: rule file site differs from the one the report lists
$ tyto capture verify --in copy --roost r --rules site
tyto capture verify: no report beside --in, so no rule file is held to its digest
```

The first three exit 2. The last scans and exits 0, since the scan found nothing.

### How verify reads the report

The report reader opens the file without following a link and refuses anything but a regular file. It reads at most
1 GiB of it (`maxReport`). It decodes the `rules` member and skips every other member token by token, so a large
`findings` list is never held. The list must look as a run writes it:

- `base` first;
- at most 17 entries (`maxRecorded`);
- every name valid and none repeated;
- every version at least 1;
- every digest 64 lower-case hex digits.

Any other report exits 2: "the report beside --in is not usable". The reader trusts tyto's own report within that
bound. It is not built to withstand a report someone crafted.

## The stamp on a trace

`tyto record sanitize` writes the stamp into the opening record of the trace it outputs, as the member `sanitized`.
It is the last thing a run writes, and only a run that exits 0 writes it.

<!-- members: stamp. A test in package sanitize holds this list to the stamp's Go type. -->
- `sanitized.sanitizer`: the tyto build that wrote it, as `--version` prints it. Printable, never empty.
- `sanitized.rules`: the rule files the run applied, as in the report. A trace reader takes at most 64
  (`trace.MaxRuleFiles`).
- `sanitized.rules[].name`: printable, never empty.
- `sanitized.rules[].version`: not negative.
- `sanitized.rules[].sha256`: the SHA-256 of the file, 64 lower-case hex digits.
- `sanitized.output`: the output's hash, as `outputSha256` defines it, with the stamp left out of `trace.jsonl`.
- `sanitized.report`: the SHA-256 of the report file's bytes.
<!-- end members -->

A trace reader refuses an opening record whose stamp breaks one of these rules. `tyto record verify` holds a stamped
trace to its stamp:

- It must hold no entry that no line of its trace names.
- `output` must equal the hash of what is there.

A stamped output that passes, with a marker the sanitizer wrote, loses the marker. `record verify` does not compare
`report` or `rules`: to tie a trace to its report, hash the report and compare it with `report`.
