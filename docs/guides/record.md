# Record a client

Record what a Redfish client sends to a BMC, and what the BMC answers, with `tyto record`. The client talks to a relay
on loopback, which passes every request to the BMC unchanged and writes each exchange to a trace. To record the BMC's
own service instead, see [capture.md](capture.md).

A trace holds the client's credentials and the BMC's real values, so treat it as raw data: read
[security.md](../security.md), keep it on the machine where it was taken, and share only a sanitized trace that
`tyto record verify` has passed.

Every flag and exit code named here is listed in [cli.md](../reference/cli.md), [config.md](../reference/config.md)
and [exit-codes.md](../reference/exit-codes.md).

## Record

Start the relay, pointed at the BMC:

```
tyto record --upstream https://192.0.2.10 --label lab1 --intent read-only --listen 127.0.0.1:18080 --insecure-upstream
```

`--upstream`, `--label` and `--intent` (`read-only` or `write`) are required. `--listen` must be a loopback address
with its port; the default is `127.0.0.1:8443`. The relay makes a certificate for the run and logs its fingerprint on
standard error at start:

```
{"level":"info","msg":"listening",...,"listen":"127.0.0.1:18080","fingerprint":"7ceff671..."}
```

`--insecure-upstream` takes the BMC's first certificate and pins it for the run, as a BMC with a self-signed
certificate needs. It is a flag of the command line alone, and is refused with `ca`. Without it the relay verifies the
BMC's certificate against the system's CAs, or against those of a PEM file named by `ca` in the `--config` file.

Point the client at the relay, and run it as you would against the BMC:

```
curl -sk -u admin:... https://127.0.0.1:18080/redfish/v1/Systems
```

Stop the relay with SIGINT or SIGTERM (Ctrl-C). It stops accepting and gives the requests in flight a fixed drain time
to finish. A second signal cuts them at once, and a third ends the run without waiting for the trace's writes.

The relay sets no deadline of its own on a connection: not on the client's handshake or its wait for a request, nor
on the dial and handshake to the BMC. It waits as long as the client does, so that a trace records the client's own
timeouts against a BMC that stalls, not the relay's. Give the client a timeout. A client that leaves ends what the
relay was doing for it, a dial or handshake to the BMC included, and its line records a timeout. A stop ends a
connection waiting for a request at once, and the drain bounds the rest.

The trace goes to `--out`, a new directory, or by default to `captures/raw/<label>-<UTC time>/` under the root of the
git work tree you run in, or under the working directory outside one. Inside a git work tree the output must be
git-ignored, or the run is refused. It holds `trace.jsonl`, `bodies/` and the `UNSANITIZED` marker.

The relay serves at most 128 client connections at once, and closes one past them before its handshake. Its trace is
held to the size every tool that reads a trace whole can take ([bounds.md](../bounds.md#record-and-traces)): past it the
run says so once in its log, and keeps no more lines, though it goes on relaying.

The relay counts refused logins and stops forwarding credentials after a fixed number (exit 11). Exit 10 means a
record was lost, or a connection was turned away at the relay's cap, so the trace is incomplete, and 13 that the
drain cut a request in flight; the rest are in [exit-codes.md](../reference/exit-codes.md).

`--debug` writes a debug log into the output directory. `path-rules`, a key of the `--config` file, names a YAML list
of patterns, each templating a path segment in the trace beside the default ones.

`tyto record` reads no environment variable. Like every tyto command but `record ipmi` it leaves alone a variable that
another command reads, and refuses, with exit 2, a `TYTO_` variable that no command reads.

## Summarize

```
tyto record summarize ~/work/captures/raw/lab1-20261208T130113Z > summary.json
```

The summary is JSON: per method and path template the count, the status counts and timing percentiles, then the
polling cadence, actions, the property names of PATCHes, session and protocol use, and errors. It holds templates,
counts, timings and property names, never a value, and says whether its input carries the marker and the sanitizer's
stamp. A template keeps a path's segments as the trace holds them, so the summary of a raw trace, one still
marked, holds its serials and names as path segments, and is raw too: keep it with the trace, and summarize the
sanitized trace to share.

## Sanitize and verify

```
tyto record sanitize --trace ~/work/captures/raw/lab1-20261208T130113Z --trace-out /tmp/lab1-trace --key ~/.tyto.key
tyto record verify /tmp/lab1-trace
echo $?
```

`record sanitize` takes the optional sanitizer key of [capture.md](capture.md#before-you-start), and writes a new
trace at `--trace-out` and its report beside it. `--metrics` with `--metrics-out` sanitizes an exporter's `/metrics`
file the same way, in the same run, with the same mapping. `--rules`, `--report`, `--emit-map`, `--map-in` and the keys
of the `--config` file are those of `tyto capture sanitize`, but for `drop-etags`. Inside a git work tree each output
must be git-ignored, as a capture's output must, or the run is refused; a metrics output is
a file, so a pattern for directories alone, such as `metrics/`, does not count for it.

In a request, the value of a member, a form field or a header whose name reads as a credential's, as
[the report's page](../reference/sanitize-report.md) lists them for an answer, is redacted where it stands. So is every
query value but those of Redfish's own parameters.

A BIOS setting that an attribute registry in the trace declares a password is redacted whatever its name is, in an answer's
`Bios` resource and in a request that sets it, and swept from the rest. Without that registry in the trace the sanitizer
cannot know such a setting by a name that says nothing, such as `SETUP001`: it is neither redacted nor found. So have the
client read the BIOS attribute registry while you record.

The sanitized trace keeps its marker. When its scan finds nothing, `record sanitize` stamps it, and a clean
`record verify` of the stamped trace then removes the marker. A metrics output is one file, so its marker stands
beside it, as `<metrics-out>.UNSANITIZED`, and `record sanitize` removes it only when the run finds nothing: a run that
exits 1 leaves the metrics output marked, raw until its findings are dealt with. `record verify` exits 0 when clean
and 1 on a finding, which it names by file and place on standard error, never by value:

```
tyto record verify: hex finding in "trace.jsonl" at "/3/respHeaderList/5/1"
tyto record verify: 1 finding
```

In a trace declared `read-only`, it also lists each request answered 2xx that is not a GET, a HEAD, or a session's
create or logout.

A finding you have checked is waived in a waiver file: a first line `{"waivers":2}`, then one JSON object per finding
with its `file` (under `trace/`, as the report names it), `pointer`, `offset` and `matcher`, and your `reason`; a
`credential` finding's also gives the member's `name` and the value's `length`. Name
the file as `waivers` in the `--config` file of `record sanitize`, so the output is stamped, and with `--waivers` to
`record verify`:

```
printf 'waivers: waivers.jsonl\n' > sanitize.yaml
tyto record sanitize --trace <trace> --trace-out /tmp/lab1-trace --key ~/.tyto.key --config sanitize.yaml
tyto record verify --waivers waivers.jsonl /tmp/lab1-trace
```

## Log ipmitool calls

`tyto record ipmi` stands in front of `ipmitool`. It appends one JSON line per call to `--log`, holding the call's
sub-command words and option names and never a value, then runs `ipmitool` with the arguments unchanged and exits as
it did:

```
tyto record ipmi --log ~/ipmi-calls.jsonl -- -I lanplus -H 192.0.2.10 -U admin -E sdr list
```

That call logs:

```
{"verbs":["sdr","list"],"options":["-I","-H","-U","-E"]}
```

The words are logged up to the first that is not one of ipmitool's own: a vendor's OEM sub-command logs `"verbs":[]`.

`--ipmitool PATH` names the program to run; the default is `ipmitool` on the path. The log is created mode 0600 and
must stay a private regular file. Exit 2 means `ipmitool` was not run. Unlike the other commands, `record ipmi` refuses
no `TYTO_` variable: it passes the environment to `ipmitool` as it is.
