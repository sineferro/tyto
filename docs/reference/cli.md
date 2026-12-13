<!-- Generated from the code by go test ./internal/cli/command -run '^TestReferences$' -update. Do not edit. -->

# CLI reference

Every command's `--help`, as the binary prints it. Flags are command-line spellings; the
settings each command also reads from its `--config` file and the environment are in [config.md](config.md),
and its exit codes in [exit-codes.md](exit-codes.md).

## `tyto`

```text
usage: tyto capture [flags], tyto capture sanitize|verify|tag [flags], tyto record [flags], tyto record sanitize|verify|summarize|ipmi [flags], tyto serve [flags], tyto roost init|check, or tyto --version

Usage:
  tyto [flags]
  tyto [command]

Available Commands:
  capture     Record a BMC's Redfish service and sanitize the capture
  completion  Generate the autocompletion script for bash, zsh or fish
  help        Help about any command
  record      Record a Redfish client's traffic to a BMC
  roost       Make or check a roost
  serve       Serve a simulated node

Flags:
  -h, --help[=true|false]      help for tyto
      --version[=true|false]   print the version of this build

Use "tyto [command] --help" for more information about a command.
```

## `tyto capture`

```text
Record a BMC's Redfish service into a capture directory and sanitize it.

The raw capture is written marked UNSANITIZED under the roost's captures/raw/, git-ignored, and kept, so a roost,
from --roost or TYTO_ROOST, is required unless both --raw and --out are given. Once the capture is complete it is
sanitized, with the key --key names or one of its own, even when the logout failed (exit 12): with --out the
sanitized capture is written there; otherwise it is staged beside the raw one as <name>.sanitized and a clean one is
moved with its report to the roost's captures/sanitized/<name>/, while one with findings stays staged, marked. --raw
writes the raw capture alone, at --out when given, else in the roost, and needs no key. A run that stops before it is
complete is not sanitized; one whose stop allows a resume is sanitized once a resume completes it.

A flag can also be set under its name in the --config YAML file, and a flag beats the file. These
settings are keys of the file alone, with no flag: interval, timeout, max-body, log-pages, log-entries, max-members, max-links, max-link-bytes, pass2-delay, denylist, waivers. These limits are fixed and no setting:
backoff-base, backoff-cap, retries, error-run, relogin-window, latency-factor, health-fails, max-unhealthy, probe-timeout, pass2-changes. The environment sets TYTO_ROOST and TYTO_KEY, as --roost and --key do, and the
credentials alone. Durations are Go durations (250ms, 5m), counts decimal integers, and a boolean
given in the file is one of 1, t, T, TRUE, true, True, 0, f, F, FALSE, false or False.

The credentials come from TYTO_USER and TYTO_PASSWORD. One unset is asked for when standard input and
standard error are both terminals, and is a usage error otherwise.

Any other TYTO_ variable that is set is refused, naming it, so that none is dropped without a word;
those that begin TYTO_TEST_ belong to the tests and are not.

Exit codes:
  0   complete and sanitized clean; the session deleted
  1   complete, but the sanitized output has residual findings: it stays marked, see the report
  2   usage or configuration error; nothing sent
  3   target unreachable before login, or its leaf certificate not the pinned one
  4   refused by policy: the safety guard tripped, a bug; or a --roost that is no roost
  5   internal error
  10  partial: stopped by the load contract, a request, runtime or log cap, a signal, or a write error; not sanitized
  11  authentication failed
  12  complete, but the logout failed: a session may be left on the BMC
  13  complete, but sanitizing did not finish: the raw capture is kept; run tyto capture sanitize

Usage:
  tyto capture [flags]
  tyto capture [command]

Available Commands:
  sanitize    Make a capture directory safe to share
  tag         Record the named states and the unit a complete capture directory shows
  verify      Run the residual scan alone over a sanitized capture directory or directory of IPMI dumps

Flags:
      --auth string              session or basic (default "session")
      --config string            YAML file of flag values
      --controller string        the controller's role (default "bmc")
      --family string            the platform family, of the roost or tyto's own: its seeds are added and its relay systems named
  -h, --help[=true|false]        help for capture
      --key string               a file of 32 random bytes, private to its owner, outside any git work tree; optional: without it the run draws a key and throws it away, so its pseudonyms cannot be matched later
      --label string             the label of the run, one path element; required
      --max-requests count       requests after which the run stops (default 50000)
      --max-runtime duration     time after which the run stops (default 2h)
      --no-probes[=true|false]   send no probe
      --note string              an operator note
      --out string               the output directory: the sanitized capture, or with --raw the raw one; default: in the roost
      --pass2 string             what the second pass fetches again: default, all or none (default "default")
      --raw[=true|false]         write the raw capture only, and sanitize nothing
      --resume string            a capture directory to go on with; only the caps, the pin and the sanitize settings may be given with it
      --roost string             the roost the run is for; read on each run, never recorded in the capture
      --rules string             names of rule files, embedded in the binary or in the roost's sanitizer directory, comma-separated; base is always applied; those the --family file names come first
      --state string             the named states the capture shows, comma-separated: at most 8 ids of lower-case words joined by hyphens
      --target string            https://host[:port] of the BMC; required
      --tls-fingerprint string   SHA-256 of the expected leaf certificate, in hex, colons allowed
      --unit string              the opaque label of the unit the capture is of: lower-case, at most 32 characters

Use "tyto capture [command] --help" for more information about a command.
```

## `tyto capture sanitize`

```text
Make a capture directory or a directory of IPMI dumps safe to share.

The output is written marked, scanned where it is written, and loses its marker only when the run finds nothing.
With --out it is written there. Without it a roost is needed, from --roost or TYTO_ROOST: the output is staged as
<input name>.sanitized under the roost's captures/raw/, and a clean one is moved with its report to the roost's
captures/sanitized/<input name>/, while one with findings stays staged, marked, and the run says where. --roost is
ignored when --out is given.

A flag can also be set under its name in the --config YAML file, and a flag beats the file; TYTO_KEY and TYTO_ROOST
name the key file and the roost as --key and --roost do. These settings are keys of the file alone, with no flag: denylist, waivers, keep-logs, replace-oui, time-shift, drop-etags, max-input, max-body.

Exit codes:
  0   clean; the marker was removed
  1   residual findings: the output stays marked, see the report
  2   usage error: a bad flag, key, input or path, or a filesystem the operator must fix
  5   internal error

Usage:
  tyto capture sanitize [flags]

Flags:
      --config string        YAML file of flag values
      --emit-map string      a new directory for the identity map, which holds originals: git-ignored, outside the output
  -h, --help[=true|false]    help for sanitize
      --in string            a capture directory or directory of IPMI dumps; required
      --key string           a file of 32 random bytes, private to its owner, outside any git work tree; optional: without it the run draws a key and throws it away, so its pseudonyms cannot be matched later
      --map-in string        a directory holding the identity map of an earlier run, whose originals join the sweep
      --metrics string       an exporter /metrics file taken with the input, sanitized with the same mapping
      --metrics-out string   the metrics file's output, a new file; required with --metrics
      --out string           the output, in the input's form; default: staged in the roost and moved into it when clean
      --report string        the report file; default <output name>.sanitize-report.json beside the output
      --roost string         the roost a default output goes into, required without --out, and whose sanitizer directory holds the rule files --rules names
      --rules string         names of rule files, embedded in the binary or in the roost's sanitizer directory, comma-separated; base is always applied
      --trace string         a recorded trace directory taken with the input, sanitized with the same mapping
      --trace-out string     the trace's output, a new directory; required with --trace
```

## `tyto capture tag`

```text
Record the named states and the unit a capture shows, after it was taken, as tyto capture --state
and --unit do when it is taken. At least one of --state and --unit is required.

The states replace any the capture records, and the unit replaces any it records; a flag not given leaves what the capture
holds. The unit is an opaque label: it follows the same rules as a unit a roost's controller set lists. Only capture.json
changes. A sanitized capture is tagged in place: capture verify reads the report beside it for its rules alone, so a late tag
changes nothing it holds the capture to, and it scans the states and the unit as it scans every member. A roost that lists
the capture holds its tags to what it records.

Exit codes:
  0   the tags are recorded
  2   usage error: a bad flag, a capture that is not complete, or a path the operator must fix
  5   internal error

Usage:
  tyto capture tag [flags]

Flags:
  -h, --help[=true|false]   help for tag
      --in string           the capture directory, raw or sanitized, which must be complete; required
      --state string        the states the capture shows, comma-separated, in place of any it records
      --unit string         the opaque label of the unit the capture is of, in place of any it records
```

## `tyto capture verify`

```text
Run the residual scan alone over a sanitized capture directory or directory of IPMI dumps,
as capture sanitize scans what it writes. Nothing is written.

With the report beside the output, <output name>.sanitize-report.json, the rule files it lists are applied, and --rules,
if given, must name the same files in the same order. The run exits 2, naming the first file that differs, when a name
or a file's digest is not the one the report lists. Without the report it says so, and holds no file to a digest.
TYTO_ROOST names the roost whose sanitizer directory holds them, as --roost does.

Exit codes:
  0   clean
  1   residual findings, each named on standard error
  2   usage error: a bad flag, input or path, or a filesystem the operator must fix
  5   internal error

Usage:
  tyto capture verify [flags]

Flags:
      --denylist string     a file of words the residual scan reports, one per line
  -h, --help[=true|false]   help for verify
      --in string           the sanitized output: a capture directory or directory of IPMI dumps; required
      --max-body bytes      the most bytes of one body of a capture directory; raises 64 MiB, up to 1 GiB (default 67108864)
      --max-input bytes     the most bytes a capture directory's files and bodies may total; raises 4 GiB (default 4294967296)
      --roost string        the roost whose sanitizer directory holds the rule files the output was made with
      --rules string        names of rule files, embedded in the binary or in the roost's sanitizer directory, comma-separated; base is always applied; default: those the output's report lists
      --waivers string      a file of waivers for residual findings
```

## `tyto completion`

```text
Generate the autocompletion script for bash, zsh or fish

Usage:
  tyto completion [flags]
  tyto completion [command]

Available Commands:
  bash        Generate the autocompletion script for bash
  fish        Generate the autocompletion script for fish
  zsh         Generate the autocompletion script for zsh

Flags:
  -h, --help[=true|false]   help for completion

Use "tyto completion [command] --help" for more information about a command.
```

## `tyto completion bash`

```text
Generate the autocompletion script for bash

Usage:
  tyto completion bash [flags]

Flags:
  -h, --help[=true|false]   help for bash
```

## `tyto completion fish`

```text
Generate the autocompletion script for fish

Usage:
  tyto completion fish [flags]

Flags:
  -h, --help[=true|false]   help for fish
```

## `tyto completion zsh`

```text
Generate the autocompletion script for zsh

Usage:
  tyto completion zsh [flags]

Flags:
  -h, --help[=true|false]   help for zsh
```

## `tyto record`

```text
Record a Redfish client's traffic to a BMC, passed through unchanged.

Listens on loopback with a certificate made for the run, whose fingerprint is logged on standard error at
start, and relays to --upstream. SIGINT or SIGTERM stops accepting and gives what is in flight --drain to
finish; a second signal cuts it at once, and a third ends the run without waiting for the trace's writes.

A flag can also be set under its name in the --config YAML file, and a flag beats the file. These settings are keys of the
file alone, with no flag: path-rules, ca. These limits are fixed and no setting: max-auth-failures, drain. --insecure-upstream is a flag alone. No
environment variable is read.

Exit codes:
  0   stopped cleanly
  2   usage or configuration error; nothing sent
  3   the upstream was never reached
  4   a request was refused as a relay
  5   internal error
  10  a record was lost
  11  the auth-failure limit was reached
  12  the upstream's certificate changed mid-run
  13  the drain cut a request in flight

Usage:
  tyto record [flags]
  tyto record [command]

Available Commands:
  ipmi        Log an ipmitool call's sub-command and option names, then run it
  sanitize    Make a trace or metrics file safe to share
  summarize   Report what a trace shows
  verify      Scan a trace for what it must not hold

Flags:
      --config string                    YAML file of flag values
      --debug[=true|false]               write a debug log into the output directory
  -h, --help[=true|false]                help for record
      --insecure-upstream[=true|false]   take the upstream's first certificate and pin it for the run
      --intent string                    read-only or write; required
      --label string                     the label of the run, one path element; required
      --listen string                    the loopback address to listen on (default "127.0.0.1:8443")
      --out string                       the output directory; default captures/raw/<label>-<UTC>/
      --upstream string                  https://host[:port] of the BMC; required

Use "tyto record [command] --help" for more information about a command.
```

## `tyto record ipmi`

```text
Log an ipmitool call, then run it.

Appends to --log one JSON line of the call's sub-command words and option names, never a value: a word is logged
only from ipmitool's own sub-command vocabulary, and the first other word ends what is logged. The log is created
0600 and must be a private regular file. ipmitool then runs with the arguments, environment and standard streams
unchanged, and its exit code is this command's.

Exit codes:
  2   usage error, an ipmitool that is not there, or a log that cannot be written; ipmitool is not run
  else ipmitool's own, or 128 and the signal's number when a signal killed it

Usage:
  tyto record ipmi --log file [--ipmitool path] [--] <ipmitool arguments> [flags]

Flags:
  -h, --help[=true|false]   help for ipmi
      --ipmitool string     the ipmitool to run (default "ipmitool")
      --log string          the file each call is logged to; required
```

## `tyto record sanitize`

```text
Make a recorded trace directory, an exporter /metrics file, or both, safe to share.

Each output is new, at --trace-out or --metrics-out, and is scanned where it is written. The report is written
beside the trace output, or beside the metrics output when there is no trace, unless --report names it. A trace
output keeps its marker and is stamped when the run finds nothing; tyto record verify then removes the marker.

A flag can also be set under its name in the --config YAML file, and a flag beats the file; TYTO_KEY and TYTO_ROOST name
the key file and the roost as --key and --roost do. The roost is read for the rule files --rules names only. These
settings are keys of the file alone, with no flag: denylist, waivers, keep-logs, replace-oui, time-shift, max-input, max-body.

Exit codes:
  0   clean
  1   residual findings: see the report
  2   usage error: a bad flag, key, input or path, or a filesystem the operator must fix
  5   internal error

Usage:
  tyto record sanitize [flags]

Flags:
      --config string        YAML file of flag values
      --emit-map string      a new directory for the identity map, which holds originals: git-ignored, outside the output
  -h, --help[=true|false]    help for sanitize
      --key string           a file of 32 random bytes, private to its owner, outside any git work tree; optional: without it the run draws a key and throws it away, so its pseudonyms cannot be matched later
      --map-in string        a directory holding the identity map of an earlier run, whose originals join the sweep
      --metrics string       an exporter /metrics file
      --metrics-out string   the metrics file's output, a new file; required with --metrics
      --report string        the report file; default <output name>.sanitize-report.json beside the output
      --roost string         the roost whose sanitizer directory holds the rule files --rules names
      --rules string         names of rule files, embedded in the binary or in the roost's sanitizer directory, comma-separated; base is always applied
      --trace string         a recorded trace directory
      --trace-out string     the trace's output, a new directory; required with --trace
```

## `tyto record summarize`

```text
Report what a trace shows of its client and its BMC, as JSON on standard output: per method and
path template the count, status counts and ttfb and duration percentiles; polling cadence; actions and the property
names of PATCHes; the flows around uploads and actions; concurrency and session use; protocol use; error answers and
slow paths. The report holds templates, counts, timings and property names, never a value, and states whether its
input carries the marker and the sanitizer's stamp. A template keeps a path's segments as the trace holds them, so
the report of a raw trace, one still marked, is raw too: keep it with the trace until the trace is sanitized.

Exit codes:
  0   reported
  2   usage error, a trace that is not one the proxy writes, or one past 65536 endpoints or 1048576 connections

Usage:
  tyto record summarize <trace directory> [flags]

Flags:
  -h, --help[=true|false]   help for summarize
```

## `tyto record verify`

```text
Scan a trace and every sidecar with the sanitizer's residual scan.

Findings are listed on standard error by file and place, never by value, and so is each request other than a GET,
a HEAD, a session's create or its logout that was answered 2xx in a trace declared read-only. On the sanitizer's
stamped output of a trace, a clean scan removes the marker; the directory must hold only what the trace names, as
its stamp hashed it.

Exit codes:
  0   clean
  1   a finding
  2   usage error, or an output that is not what the trace and its stamp say
  5   internal error

Usage:
  tyto record verify [--denylist file] [--waivers file] <trace directory> [flags]

Flags:
      --denylist string     a file of words that must not appear, one a line
  -h, --help[=true|false]   help for verify
      --waivers string      a file of waived findings, each naming its file relative to the trace
```

## `tyto roost`

```text
Make or check a roost: a directory laid out to hold one site's characterization data beside its captures.
capture and serve take one with --roost.

  roost.yaml            marks the directory a roost
  .gitignore            keeps captures/raw/ and captures/sanitized/ out of the roost's history
  families/<name>.yaml  a family: one of tyto's baselines, and what the family supplements it with, and the sanitizer
                        rule files its captures apply
  sanitizer/<name>.yaml a sanitizer rule file, which may only make sanitizing stricter
  platforms/<name>/     a platform tree
  machines/<name>.yaml  a machine: the oracle a test builds its fixture from
  scenarios/<name>.yaml a scenario: steps run against every machine that has what it needs
  tools/<name>.yaml     a tool under test: how it is built or found, run, and what it writes
  tools/<name>/         the sources a tool's build copies (optional)

Exit codes:
  0   done
  2   usage error: a bad flag or argument, or a directory that is not there or cannot be used
  4   the roost is refused
  5   internal error

Usage:
  tyto roost [flags]
  tyto roost [command]

Available Commands:
  check       Check a roost
  init        Make a directory a roost

Flags:
  -h, --help[=true|false]   help for roost

Use "tyto roost [command] --help" for more information about a command.
```

## `tyto roost check`

```text
Check the roost at DIR, the working directory by default: roost.yaml, every family over its baseline,
every platform tree for each of its bundles, each sanitizer rule file against base and each family's against the files
there, each machine over the platform tree that models it and the profile of its family, as serve would at a node's
start, each tool file and the source directories it names, which are walked but never built or run, and each
scenario's operator steps and scheduled entries against the operator API: an act it does not have, a body it refuses or
a status it does not answer is refused with the scenario's file and the step's or entry's index, and a client step that
names a tool the roost lacks, or checks what the tool's output cannot give, is refused. Nothing outside the layout is
read but the sanitized captures the platform trees name, one at a time, within a byte budget for them all; a tree whose
capture the checkout does not hold is listed, one line for its set, and the check goes on.

Exit codes:
  0   done
  2   usage error: a bad flag or argument, or a directory that is not there or cannot be used
  4   the roost is refused
  5   internal error

Usage:
  tyto roost check [DIR] [flags]

Flags:
  -h, --help[=true|false]   help for check
```

## `tyto roost init`

```text
Make DIR a roost. DIR, absent or empty, gains roost.yaml, the .gitignore and the families and
platforms directories; its parent must exist. init never runs git.

Exit codes:
  0   done
  2   usage error: a bad flag or argument, or a directory that is not there or cannot be used
  4   the roost is refused
  5   internal error

Usage:
  tyto roost init DIR [flags]

Flags:
  -h, --help[=true|false]   help for init
```

## `tyto serve`

```text
Serve a sanitized capture directory as a simulated node: the Redfish API over HTTPS, and the operator API.
Each part of the capture is answered by the controller that answered it, on the protocol profile its bodies'
BMC image selects; writes are refused as the family refuses them, and change nothing. With --replay-writes=pin a
PATCH of a captured resource is stored as an operator pin instead: it reads back as written until cleared, status
lists it, and the request log marks it and each answer it changes.

Operator pins force a value of a resource until cleared, bypassing everything the node holds: POST
/admin/v1/pins/set takes {"controller", "path", "pointer" or "metricProperty" and "metricId", "value"}, and
/admin/v1/pins/clear the same without the value. A metric report's entry is named by the property it reports, and
by its id where two report one property, never by its place in the list. A pinned value is written in the form the
captured one takes.

The capture's family is the one it records, unless --family names another; a capture that records none needs
--family. The family's rows for the BMC image's line, channel and level select the profile; an image no
row names is listed unvalidated and served on the family defaults. --roost, or the TYTO_ROOST variable, names a
roost (see tyto roost --help): its families load beside tyto's own, and one with a name tyto already has is refused.

--platform names a platform tree of the --roost, and --bundle the bundle in it the node runs, which may be left out
when the tree has one: the capture --replay names is then modelled on the tree, served through the platform's
machine, its bound values moving with the machine's state, and the BMC judges writes as the family does, refusing
and listing in status each write no model stands behind. The operator API gains the machine's physical acts
(POST /admin/v1/machine/button, ac-loss, ac-restore, ac-cycle, reseat, replace, firmware, hold and release), how a
computer's OS answers a graceful request (POST /admin/v1/machine/os {"computer", "response": honours, ignores or
delays, and "delay" with delays}), the controllers' reset, factory-default, lockdown and unlock
(POST /admin/v1/controller/...), and GET /admin/v1/snapshot
and POST /admin/v1/restore of the machine and each controller's durable state, which drops every pin. A reset of a
controller, by the operator or by the BMC's own Manager.Reset, takes it down for its boot: the BMC then drops every
connection unanswered, sessions ended, and the relayed controller answers through the BMC's not-ready form. The
controllers' power is the machine's: while its AC is lost every controller is dark, the BMC dropping every connection
unanswered, writes included, and their sessions end with it; when the AC comes back each boots as after its reset. An
AC cycle is a loss and a return at once: the controllers lose their sessions and boot. A restore of a snapshot taken
without AC leaves them dark, and one taken with it finds them up. A panic in the relayed controller takes it alone
down, listed among the failures, until the operator resets it. A model is not served with --replay-writes=pin.

--scenario names a scenario of the --roost and serves a node at its start: the machine it applies to (--machine names it,
and may be left out when there is one), on the bundle the scenario gives it, with the machine's own capture. The
scenario's steps are not run, but its schedule is: each node is loaded with its entries before it is announced, those due
at once are made, and the rest fall due on the node clock. A node that refuses an entry ends the start with exit 4. It
excludes --replay, --platform, --bundle and --family.

The operator API's token is read from TYTO_ADMIN_TOKEN only, and holds at least 16 bytes. Keep the operator
listener off any network the tool under test can reach: loopback (the default) or unix:<path>; status reports
exposure otherwise. It speaks plain HTTP, not TLS. A clock advance steps at most 24 hours.

With --count N it serves N nodes in the one process, node i on the ports --addr and --admin-addr name plus
i-1 (a port of 0 binds any free one), or on unix:<path>.i; it prints each node's two addresses in turn. Each
node serves its own identity, drawn from the capture's under --deployment-id and its number, so the same
deployment id and number always serve the same identity. A panic in one node restarts that node alone, as after
an AC restore, and is listed in its own run validity. --inventory writes one record per node, mode 0600: its
address, the first Administrator to log in as, and the serials, UUIDs and MACs it serves. Every node draws its
own IPv4 addresses from the same 508 reserved ones, so --count times the capture's addresses may not pass 508.

Exit codes:
  0   stopped by a signal
  2   usage error: a bad flag, setting or address
  4   the input is refused
  5   internal error

Usage:
  tyto serve [flags]

Flags:
      --accounts string        file of the accounts that may log in, one user:password:role per line; over the settings file; with none, one Administrator is generated
      --addr string            the Redfish listener's host:port (default ":8443")
      --admin-addr string      the operator listener's host:port, or unix:<path> (default "127.0.0.1:9443")
      --bundle string          the bundle of the --platform tree the node runs; the tree's only one, by default
      --config string          YAML file of flag values
      --count count            the number of nodes to serve, from 1 to 64 (default 1)
      --deployment-id string   the deployment the nodes' identities are drawn for; with --count above 1, or set, each node serves its own
      --family string          the capture's controller family; the one the capture records, by default; only with --replay
  -h, --help[=true|false]      help for serve
      --inventory string       the file to write each node's record to
      --machine string         the machine the scenario starts; the only one it applies to, by default; only with --scenario
      --platform string        the platform tree of --roost to model the capture on
      --replay string          the capture directory to serve, or to model with --platform; with --platform alone, the tree's own capture is served
      --replay-writes string   what a write does: refuse, as the family refuses it, or pin, stored as an operator pin (default "refuse")
      --roost string           the roost whose families load beside tyto's own
      --scenario string        the scenario of --roost to serve at its start: the machine's tree at the bundle it names, with the machine's own capture; excludes --replay, --platform, --bundle and --family
      --seed string            the node's seed, in hex, from which every draw is made, so that a run repeats: session ids and tokens, the draws of protocol faults and of desync; drawn afresh for each node where not given; status reports it
```
