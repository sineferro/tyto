# Capture a BMC

Record a BMC's Redfish service with `tyto capture`, make the recording safe to share, and check it. To record what a
Redfish client sends to a BMC instead, see [record.md](record.md). [characterize.md](characterize.md) walks the
whole loop a capture starts, from capture to compare, on a simulated unit.

Read [security.md](../security.md) first. A raw capture holds real names, addresses, serials and secrets. It stays on
the machine where it was taken: never commit it, copy it to a shared place or upload it. A sanitized capture is safe to
share only once you have read its report and `tyto capture verify` exits 0.

Every flag, setting and exit code named here is listed in the references: [cli.md](../reference/cli.md),
[config.md](../reference/config.md) and [exit-codes.md](../reference/exit-codes.md).

## Before you start

Build the binary: `go build` (or `make build`) writes `./tyto`. The examples assume it is on your path.

Make a roost to hold the captures, unless you have one. A roost is a directory that keeps one site's data; its
`.gitignore` keeps `captures/raw/` and `captures/sanitized/` out of its history.

```
mkdir -p ~/roosts && tyto roost init ~/roosts/lab
```

A sanitizer key is optional. Without one, each run draws a fresh key, uses it and throws it away, and logs
`sanitizing with a key of its own`: pseudonyms agree within the run, but nothing afterwards can match them, or confirm
a guessed original against one. To have the same
pseudonym for the same original in every run, make a key: exactly 32 random bytes, readable by you alone, outside
any git work tree, and give it with `--key`. Keep it as you keep the raw captures.

```
(umask 077; head -c 32 /dev/urandom > ~/.tyto.key)
```

The BMC's credentials come from `TYTO_USER` and `TYTO_PASSWORD`, never from a flag or a file. When one is unset and
standard input and standard error are both terminals, capture asks for it. Set them on the capture command alone, not
exported: every tyto command refuses, with exit 2, a `TYTO_` variable it does not read. `tyto capture verify` reads
only `TYTO_ROOST`, `tyto capture sanitize` and `tyto record sanitize` read only `TYTO_KEY` and `TYTO_ROOST`, and
`tyto roost` and the other `tyto record` commands read none; [config.md](../reference/config.md) lists the variables
each command reads. The same holds for `TYTO_KEY` and `TYTO_ROOST`, so the examples pass `--roost`, and `--key` where
they use a key, instead.

## Try it on a node of your own

No real BMC is needed to learn the steps. `tyto serve` makes a simulated one, and capturing it leaves what capturing a
real unit leaves, in a roost. Start a node from a checkout's artificial test roost, with an accounts file and a token as
[serve.md](serve.md) describes, in a terminal of its own:

```
(umask 077; echo 'admin:example-password-1:Administrator' > accounts)
TYTO_ADMIN_TOKEN=$(head -c 24 /dev/urandom | base64) \
    tyto serve --roost testing/roost --platform boot --accounts accounts --addr 127.0.0.1:18443
```

Then capture it from a shell where `TYTO_ADMIN_TOKEN` is not set, as the capture below does, with
`--target https://127.0.0.1:18443 --insecure` in place of the pin, and the credentials of the accounts file. Every
step below works on what it leaves.
Stop the node with Ctrl-C when you are done.

## Capture

```
TYTO_USER=admin TYTO_PASSWORD=... \
    tyto capture --target https://192.0.2.10 --tls-fingerprint "$FP" --label lab1 --roost ~/roosts/lab
```

`$FP` is the BMC's certificate fingerprint: see [Pin the certificate](#pin-the-certificate) for how to get it.

`--target` (`https://host[:port]`) and `--label` (one path element, which names the output) are required. Make the
label the unit's model, or its leading part up to a hyphen: when the capture is served, tyto warns if the label does
not name the model the BMC reports. A roost, from `--roost` or `TYTO_ROOST`, is required unless both `--raw` and
`--out` are given; without one the run exits 2 and sends nothing.

The run is read-only and polite. It spaces its requests, backs off after failures, and stops at its caps. It logs one
JSON line per event on standard error. A clean run, its settings line left out and each line trimmed:

```
{"level":"info","msg":"run started",...,"out":".../captures/raw/lab1-20261208T130052Z"}
{"level":"info","msg":"run ended",...,"stop":"complete","exit":0}
{"level":"info","msg":"sanitized",...}
tyto capture sanitize: report .../captures/sanitized/lab1-20261208T130052Z.sanitize-report.json
tyto capture sanitize: review the report before sharing the output
```

The run follows the links of every JSON answer, also one sent with a byte order mark, as `text/plain` or with no
`Content-Type`, and keeps its bytes as sent. It warns `an answer gave no links`, naming the resource, when the service
root or a collection links nothing and does not say that it is empty, when JSON cannot be read whole, and when a resource
right under the root is no JSON: what such an answer should link is not in the capture, though the run ends `complete`.

What the run leaves in the roost:

```
captures/raw/lab1-20261208T130052Z/            the raw capture, marked UNSANITIZED; kept, never shared
captures/sanitized/lab1-20261208T130052Z/      the sanitized capture, when the scan found nothing
captures/sanitized/lab1-20261208T130052Z.sanitize-report.json
```

The run records the BMC first, then sanitizes what it recorded. The sanitized output is written marked, scanned where
it is written, and loses its marker only when the scan finds nothing left. An output with findings stays marked, in
`captures/raw/<name>.sanitized/`, and exit 1 says so. A raw capture directory holds `capture.json`, `requests.jsonl`,
`links.jsonl`, `probes.jsonl`, `volatile.json`, `bodies/` and the `UNSANITIZED` marker.

### Pin the certificate

The run verifies the BMC's certificate, by the system's CAs or those of the PEM file the `ca` key of the `--config`
file names, unless `--tls-fingerprint` pins it. Most BMCs serve a self-signed certificate, which no CA verifies: the run
refuses it, exits 3 before it sends a request, and logs the certificate's fingerprint as `leafSha256`. Check that
fingerprint against the BMC, then pass it as `--tls-fingerprint` (hex, colons allowed): the run then takes the
certificate it names, and no other. A run whose certificate is not the pinned one exits 3 before it logs in. A run
refused at its first connection removes the raw capture it began, which holds no answer. One refused on a later
connection keeps what it read, at `--out` or in the roost, but cannot be resumed.

`--insecure` takes the first certificate unverified, logs its fingerprint once at warn level, and holds the run to
it, as a pin would. It is for a BMC you cannot check otherwise, such as a node of your own on loopback; it cannot be
given with `ca`, and a pin given with it holds. A resume holds to the certificate an earlier run met, if any, as if
pinned, and then refuses `ca`.

### Useful flags

- `--family NAME`: the unit's family, a file of the roost or tyto's `dmtf` baseline. Its seeds join the crawl, and the
  rule files it names under `sanitizerRules` are applied before those of `--rules`. The capture records the name, and
  the tools read the capture as that family unless `tyto serve --family` names another. A capture that records none, or
  one the roost does not hold, cannot be modelled on a platform tree, is refused by `tyto roost gaps` and
  `tyto roost scaffold`, and is served only with `--family`. Give it its family after the fact, in place, with
  `tyto capture tag --in DIR --family NAME`, before `roost gaps` or `scaffold` reads it. The tag has no roost, so it
  holds the name to a family's form alone, a letter or digit then at most 127 letters, digits, dots, underscores and
  hyphens, and a tool that reads the capture refuses a family its roost and tyto lack. `capture verify` scans the family
  of a sanitized capture tagged so as it scans every member, so a family shaped like an identifier is a finding.
- `--rules NAMES`: more rule files, comma-separated, each embedded in tyto or in the roost's `sanitizer/` directory.
  `base` is always applied. A file is read before anything is sent, so a bad one exits 2.
- `--out DIR`: write the sanitized capture there instead of into the roost. It must be new.
- `--auth basic`: use Basic auth instead of a session.
- `--max-requests`, `--max-runtime`: the caps that are flags. A run that reaches one exits 10 and can be resumed.
- `--no-probes`, `--pass2 default|all|none`, `--controller`, `--note`.
- `--state a,b`: the named states the unit was in, which only the operator at the chassis knows, such as `psu2-pulled`: at
  most 8, each of lower-case words joined by hyphens. The capture records them in `capture.json`, and a roost that lists the
  capture must tag it with the same states. A capture already taken is tagged after the fact, in place, with
  `tyto capture tag --in DIR --state a,b`, which replaces what it recorded and refuses a capture that is not complete.
  `capture verify` scans the states of a sanitized capture tagged so as it scans every member, so a state shaped like
  an identifier is a finding. Sanitize never rewrites a state: one that holds a value the capture's bodies hold is
  refused, exit 2, and the raw capture must be tagged with another before it is sanitized.
- `--unit LABEL`: the opaque label of the unit the capture is of: lower-case, at most 32 characters, the label a roost's
  controller set gives its capture's `unit`. The capture records it in `capture.json` beside the states, and a roost
  that lists the capture is refused if its entry names another unit; with no unit on one side, nothing is checked. A
  capture already taken gets it with `tyto capture tag --in DIR --unit LABEL`, which sets or replaces it. `tag` takes
  `--state`, `--unit`, `--family` or any of them together, and leaves what a flag does not name. Sanitize refuses a unit
  that holds a value of the capture, as it does a state. Like `--state`, it is a first-run setting: a resume refuses a
  changed one.
- `--config FILE`: a YAML file of settings. A flag beats the file. Some settings are keys of the file alone, such as
  `interval`, `timeout`, `max-body`, `denylist` and `waivers`; others are fixed. [config.md](../reference/config.md)
  lists each with where it may be given.

For example, a lab BMC that tolerates a faster crawl:

```
printf 'interval: 10ms\npass2-delay: 1s\n' > fast.yaml
TYTO_USER=admin TYTO_PASSWORD=... \
    tyto capture --target https://192.0.2.10 --tls-fingerprint "$FP" --label lab1 --roost ~/roosts/lab --config fast.yaml
```

### Raw only

`--raw` records and sanitizes nothing. `--key` and `--rules` are refused with it. It is a flag of the command line
alone: no file or variable can skip sanitizing. With `--out` it writes the raw capture there and needs no roost;
otherwise it writes into the roost's `captures/raw/`. Sanitize it later with `tyto capture sanitize`.
The directory must be new, or hold only what a run killed before its first request left there. `--resume` refuses such a
leftover, which holds nothing to resume: capture again, and remove it if it is in the way.

## Check before you share

Read the report. It lists counts, what was dropped, what was kept in place, and any findings, by location and never by
value. Then run the residual scan alone and read its exit code:

```
tyto capture verify --in ~/roosts/lab/captures/sanitized/lab1-20261208T130052Z
echo $?
```

`capture verify` writes nothing. It exits 0 when the scan is clean and 1 when it finds something, naming each
finding's file and JSON pointer on standard error. Run on a raw capture, which has no report beside it:

```
tyto capture verify: no report beside --in, so no rule file is held to its digest
tyto capture verify: finding in "bodies/24.json" at "/UUID"
tyto capture verify: finding in "bodies/61.json" at "/MACAddress"
tyto capture verify: finding in "bodies/150.json" at "/UUID"
tyto capture verify: 3 residual findings
```

With the report beside the output, as a roost run leaves it, verify applies the rule files the report lists. A
`--rules` you give must name the same files in the same order, and a rule file whose name or SHA-256 differs from
the report's exits 2, naming the file. `base` is not held to its digest, since a tyto upgrade changes it. Without a
report beside the output, verify says so on standard error and holds no file to a digest. When the rule files are a
roost's, give `--roost`, or verify exits 2 with the file unknown.

`--denylist FILE` adds words the scan reports, one per line. `--waivers FILE` waives findings you have checked: a
first line `{"waivers":2}`, then one JSON object per finding with its `file`, `pointer`, `offset` and `matcher`, as
the report gives them, and your `reason`. A `credential` finding's waiver also gives the member's `name`, as the
output body spells it, and the value's `length`, as the finding's context gives it; it waives no other value that
comes to stand at the place.

A collected original glued inside a longer token (a serial inside a longer name, a password written against other
text) is left as it stands and reported as a `kept-<class>` finding, which exits 1 until you waive it or fix the rule
that collected it. Past 64 places of one original, one finding counts the rest, and one waiver of it waives them.
[The sanitize report](../reference/sanitize-report.md) says which are reported.

## When a run does not end clean

- **1**: the sanitized output has findings. It stays marked, staged beside the raw capture as
  `captures/raw/<name>.sanitized/`. Read the report. Remove the staged output and its report, adjust the rules or
  waive what you have checked, then sanitize the raw capture again: a staging name that exists is refused.
- **3**: the BMC could not be reached, or answered the login with neither a 2xx nor a 401 or 403 (a 503, a 429, a
  400). The login is sent once. Resume the run once the BMC answers.
- **10**: a cap, the load contract, a signal or a write error stopped the run. Nothing is sanitized. Resume it, but
  for a stop of `max-bodies` or `max-line` in `capture.json`: the capture passed a bound no run raises, and it ends.
  After a write error, such as a full disk, make room first: the log says `the output could not be written`, and
  `capture.json` may name no stop.
- **11**: the BMC refused the credentials: a login answered 401 or 403, which is never sent again, or a resource the run
  had read before came to answer 401 as well. A resource that alone answers 401 to a session the BMC still takes does not
  end the run: its 401 is recorded, a warning in the log names it, and the run goes on. To tell the two apart the run logs
  in again once, then asks again for the first resource it read. With Basic auth there is no login, and a 401 to the first
  request that carries credentials ends the run.
- **12**: the logout failed, so a session may be left on the BMC; the request log names it. The capture is sanitized
  all the same.
- **13**: sanitizing did not finish. The raw capture is kept; run `tyto capture sanitize` on it, with `--rules`
  naming the rule files the run applied: the family's, then those of its `--rules`.

When more than one applies, 12 is reported before 13, and 13 before 1. With `--raw` there is no 1 or 13.

### Resume

```
TYTO_USER=admin TYTO_PASSWORD=... \
    tyto capture --resume ~/roosts/lab/captures/raw/lab1-20261208T130140Z --target https://192.0.2.10 \
    --max-requests 100000 --roost ~/roosts/lab
```

`--resume` takes the settings the first run recorded. Only these may be given with it: `--target` (required, and the
recorded one), `--max-requests` and `--max-runtime` (only raised), `--tls-fingerprint`, `--insecure`, `--roost`,
`--key`, `--rules`, `--raw` and `--out`. `--out` names the sanitized output, so it is refused with `--raw`. A `--config` file
may give the same settings but the caps; its other keys are ignored, as the first run's stand. Give `--roost` again
if the first run named a family. A resume settles the rule files afresh: the family's apply again, but a name the first
run gave with `--rules` must be given again. The key is taken afresh too: a resume given no key draws one of its own
for the whole capture, and logs `sanitizing with a key of its own`, even when the first run was given `--key`. Give
`--key` again to keep the pseudonyms of your other runs. A resumed run that completes is sanitized as a first run is.

A resume goes on where the run stopped. It asks again for a resource whose answer a signal cut short, and follows what
that answer links; the cut request keeps its line. A failure the BMC gave itself, such as a 503 or a refusal, stands, and is
not asked again. A probe is never sent twice.

## Sanitize a capture alone

`tyto capture sanitize` sanitizes a raw capture directory, or a directory of IPMI dumps (one holding any of `fru`,
`sdr`, `sel`, `lan-print`, `mc-info` and `mc-guid`). A directory that fits both forms, or neither, is refused.

```
tyto capture sanitize --in ~/roosts/lab/captures/raw/lab1-20261208T130052Z --key ~/.tyto.key --out /tmp/lab1-sanitized
```

`--in` is required, and so is `--roost` or `--out`. `--key` is optional: leave it out and the run draws a key of its
own and discards it. With a roost and no `--out`, the output goes into the roost's `captures/sanitized/<input name>/`
as a capture run's does. `--roost` is ignored when `--out` is given, but for finding the rule files `--rules` names.
The report goes beside the output unless `--report` names it. The exit codes are 0 clean, 1 findings (the output stays
marked), 2 usage, 5 internal.

The identity map records which original became which pseudonym. It holds originals, so treat it as raw data.
`--emit-map DIR` writes it to a new directory outside the output. `--map-in DIR` reads one from an earlier run made
with the same key, so later captures of the same units keep the same pseudonyms. It needs `--key`: with none it is
refused, exit 2. A map written by a run with no key can never be read back, since no key matches it; it is the only
link from that run's pseudonyms to their originals, so keep it as raw data or delete it.

A value a rule classes as a secret is redacted where it stands and swept from the rest of the capture. When the value
is an ordinary word, a member name or enum value of the DMTF schemas, or a string a vocabulary rule's member such as
`Manufacturer` holds alone that no rule also gives as a name, it is redacted where the rule classed it and replaced
wherever it stands inside a longer string, in its percent-encoded and base64 forms too. Where a string holds the word
whole, as an enum value or an `Id` does, it is kept, since replacing it would rewrite every schema and resource that
uses the word, and each such place is listed for review. Member names keep it as well, and so does a URL or a pointer
where the word is a whole segment of its path, a place also listed for review; text after a URL or a file's path is
swept as any text is. Default passwords such as `admin` or `password` are such words, so read those places before you
share the capture.

A BIOS setting under a name that reads as a credential's is no `credential` finding when the attribute registry the
`Bios` resource names, held in the capture, declares that attribute an enumeration and lists the value: it is one of a
fixed set of choices, not a secret. With that registry missing, unreadable or too large, the value is reported. A setting
that any attribute registry in the capture declares a password is redacted whatever its name is, and swept from the rest of
the capture as a value a rule classes is, so take the registries with the capture.

`--trace` and `--metrics` sanitize a recorded trace and an exporter's `/metrics` file taken with the capture, with the
same mapping, into `--trace-out` and `--metrics-out`. The metrics output is marked by `<metrics-out>.UNSANITIZED`
beside it, which comes off only when the run finds nothing. Inside a git work tree `--out`, `--trace-out` and
`--metrics-out` must be git-ignored, or the run is refused. Keys of the `--config` file tune the sweep: `keep-logs`, `drop-etags`,
`time-shift`, `replace-oui`, `max-input` and `max-body`.

## Serve what you captured

`tyto serve --replay DIR` serves a sanitized capture directory as a simulated node. It refuses one that still carries
its marker, with exit 4, and one that records no family unless `--family` names one (`dmtf` is always there).
[serve.md](serve.md) shows the whole command, and `tyto serve --help` says how a capture is served on its family and who
may log in.

To model the unit on a platform tree, which makes it move as the machine does, take the capture with `--family` naming a
family of the roost, then name the sanitized capture in the tree's set, as
`captures: [{sanitized: lab1-20261208T130052Z}]`. `tyto serve --roost ~/roosts/lab --platform <tree>` then serves it.
[first-roost.md](first-roost.md) writes a tree. A capture taken with no family of the roost's fails `tyto roost check`
with `the capture's family is not among the profiles`, until `tyto capture tag --family` records one. A capture of a BMC
that serves a body strict JSON refuses, such as one with a name given twice, is refused until the set declares that body
under `defects`; [the roost reference](../reference/roost.md#controller-sets-controllerscontrollerlevelyaml) says how. A
checkout that lacks the capture still passes `tyto roost check`, which lists the set that names it.

## Compare what is served with what was captured

`tyto roost compare [DIR]` proves that what tyto serves of a roost is what its captures hold. It checks the roost as
`tyto roost check` does and refuses one that fails, before it serves anything. Then, for each set whose file lists
captures, or each set `--set` names as `<tree>/<controller>/<level>`, it serves the set's primary capture, the first it
lists, as `tyto serve --platform` serves the tree, on loopback alone, with the node's time held at the instant the
capture shows, so that the model answers as captured however long the crawl takes: the capture's start, or the latest
metric report entry Timestamp it holds where that is later. It captures the node with tyto's own capture into
a private directory it removes, under the crawl caps the set's capture records, from the family's seeds and every path
the capture holds that none of its answers links, so that it reads what the capture read even where the family it is
read as now names other seeds than the one it was taken with. It holds every answer to the captured one: status,
headers and body, but for what is live: the Date, a `DateTime` that shows the controller's clock, where both are dates of
one form, the session and account collections' members, a metric report's times, and the ETag and length that move with
them. The framing of an answer either
side gave chunked alone, `Transfer-Encoding: chunked` and `Content-Length`, is the transport's, which any client reads either
way, so it is not compared; the body is. Another transfer coding, and an answer framed both ways, are not the transport's, and
are compared. The other captures a set lists are not compared: no start serves them.

```sh
tyto roost compare ~/roosts/lab --set lab/bmc/L1
```

A set that serves its capture prints `same`. One that does not prints its differences counted by class, then one line
each: the resource's path, the class, and the header's name or the JSON pointer into the body. No value is printed,
from either side. Any difference exits 10. A set is listed as not compared, and exits 11 where no other set differs,
when the checkout does not hold its sanitized capture or no bundle serves it. One whose served node's capture stopped
before it completed is listed with the reason, and exits 12. A difference sits where the tree's model answers otherwise than the
capture, such as a stated row or a capability. `tyto roost compare --help` lists the classes.

Compare proves that served equals captured. It says nothing of how closely a capture, or the model built on it,
follows the hardware.
