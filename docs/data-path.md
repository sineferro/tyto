# The data path

Real data goes in at one end and a simulated node comes out of the other. Capture is read-only toward the BMC. Every
hop that touches real data writes marked output, and the marker comes off only after a sanitizer's scan is clean.

```
real BMC --capture--> raw capture --sanitize--> sanitized capture --> roost --> serve
                      (marked, kept) (staged, marked until clean)          \-> roost check, scenarios

client <--record--> real BMC
            \-> raw trace --record sanitize--> stamped trace --record verify--> clean trace
                (marked)                       (still marked)                  (marker removed)
```

`tyto capture` runs the sanitize step itself once the capture is complete; `tyto capture sanitize` runs it alone on a
raw capture kept from an earlier run.

## Capture

`tyto capture` crawls a BMC's Redfish service and writes a capture directory. It is read-only: it sends GET, plus the
session create and logout it needs, and nothing else; a guard refuses any other request before it is sent. It is polite:
it spaces requests, backs off after failures, stops at its caps, and logs out on every exit path. A run that stops
before it is complete is partial and is not sanitized; one whose stop allows it goes on with `--resume`, and is
sanitized once the resumed run completes it.

Capture sanitizes by default, with the key file `--key` names or a key of its own. Only the command line can skip
that, with `--raw`: the settings file refuses a `raw` key, and the environment has no variable for it. The raw
capture is always kept in a roost, so a roost (`--roost` or `TYTO_ROOST`) is required unless both `--raw` and `--out`
are given.

## Record

`tyto record` sits between a client and a BMC: a relay on loopback, with a certificate made for the run, forwards the
client's requests and writes a trace of them. It is not read-only: it relays whatever the client sends, writes
included, with the Host header set to the upstream's. After a fixed number of refused logins it stops forwarding any
session create or request with an `Authorization` header, and refuses it instead. `--intent` (`read-only` or `write`)
is required and only declares what the run should have been; `record verify` reports afterwards any write that succeeded in
a trace declared read-only.

The trace holds each exchange as sent: method, raw and templated path, query, every header with its value, status,
timings, and body hashes and sizes, with the bodies in sidecar files under caps. A raw trace therefore holds the
client's credentials. It is marked and must be sanitized before it is shared. Its format is in
[reference/trace-format.md](reference/trace-format.md).

## What raw means, and the marker

Raw output holds real names, addresses, serials and secrets. It is marked with an `UNSANITIZED` file in its directory.

1. Capture and record create the marker with the output, as its first file, before any real value is written.
2. Sanitizing never edits the raw output. It writes a new output, marked, and scans it where it is written. A default
   output is staged and moved to its destination after a clean run. A run with findings leaves the output marked and
   says where.
3. A capture output loses its marker when the sanitizer's scan finds nothing. A trace output is different: the sanitizer
   writes it with a fresh marker and stamps it, and `record verify` removes the marker, and only from a stamped output
   that is unchanged, holds only what the trace names, and whose marker the sanitizer wrote.
4. `capture verify` runs the scan alone over a sanitized capture and writes nothing.
5. A run that fails after the marker went puts it back.
6. Serve refuses a capture that carries a marker, in its directory, in one below it or in any above it, with exit 4.
   It does not check `--roost`, `--accounts` or `--config` files for markers.

A raw output inside a git work tree must be a path git ignores; a run refuses one that is not, before it writes.

## Sanitize

Stages, in order: collect the original identifiers (serials, addresses, names, UUIDs, tokens) by shape and by where they
sit; draw a pseudonym for each and settle what is kept, shifted or dropped; sweep the originals out of bodies,
headers, free text and log entries; scan what was written for anything still found, plus the operator's denylist;
write the report of counts, drops, what was kept in place (by location, never value), the rule files applied, and
findings.

Rule files say how a property is treated by its name. `base`, built into tyto, always applies. A family adds the rule
files its captures apply, and `--rules` adds more, each from the roost's `sanitizer/` directory; a roost's rule file
may only make sanitizing stricter. The report lists each file it applied with its SHA-256 digest. `capture verify`,
given the output with its report beside it, applies the same files and refuses (exit 2) a roost or family file whose
digest has changed; `base` is not compared, so an output made by an older tyto still verifies.

`base` carries public vocabulary taken from vendors' published documentation, such as attribute names and support and
download hosts. Other vendors' public names are welcome as additions, as are field reports of names the rules miss.

Pseudonyms are keyed. By default a run draws a fresh 32-byte key and throws it away, so its pseudonyms cannot be
matched afterwards. With `--key`, a 32-byte key file the operator holds, private to its owner and outside any git work
tree, the same key gives the same pseudonym for the same original, so captures of one fleet stay consistent. The
identity map says which original became which pseudonym and holds originals: it is raw data, written only on request
(`--emit-map`), to a new directory outside the output. Only a run given the key that wrote a map can read it back with
`--map-in`, so the map of a run with no key can never be.

A clean report is necessary to share and not sufficient: read it.

## Where outputs live

Raw output stays at git-ignored paths. A capture's raw directory is kept in its roost's `captures/raw/`, unless `--raw`
and `--out` name another place. A clean sanitized capture is moved into the roost's `captures/sanitized/` with its report
beside it; one with findings stays staged in `captures/raw/`, marked. A trace goes to `--out`, or to `captures/raw/` at
the root of the git work tree. The guides to [capturing a BMC](guides/capture.md) and
[recording a client](guides/record.md) give every flag and path.

## Serve

`tyto serve --replay DIR` picks the family a capture is served on in one order everywhere: the family named explicitly
(`--family`), else the one the capture recorded, else it refuses. With `--platform` the capture is modelled on a
platform tree of the roost, and must be the one the tree's exposing set is keyed by. `--platform` alone serves the
capture that set references, a roost machine's or a sanitized capture of the roost, on the family it records. The
run's validity listing names the family and whether tyto or the roost defined it. It does not say whether the flag or
the capture chose it.

`tyto roost check` starts each platform tree of the roost at each bundle on its exposing set's primary capture, and
each bundle and switches a scenario starts a machine on, as serve starts a node, so what serve would refuse at those
starts fails the check. Of the captures it reads only the sanitized ones a set lists, and lists one the checkout does
not hold without refusing it: serve can still refuse a capture the check did not read, or one it listed.

A set lists one to sixteen captures, the first the primary, each a roost machine, with the switches it turns on, or a
sanitized capture of the roost, `captures/sanitized/<name>`, and may tag it with the host's power, named states and a
unit. Serve imports only the capture it serves, the primary unless a start names another the set lists; the check admits
each capture listed. A capture may declare the answers in that capture that strict JSON refuses, which are served as
captured and read for nothing else; see
[the roost reference](reference/roost.md#controller-sets-controllerscontrollerlevelyaml).
