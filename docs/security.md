# Security

tyto handles real BMC data on the way in, and serves a node to the tools under test on the way out. This page says what
it protects, against what, and where the lines are drawn. Read it before you capture a BMC.

## Assets

| Asset | Why it matters |
|---|---|
| Credentials | A BMC login, a served account, the operator API's token. They grant control |
| Identifiers | Serials, MAC and IP addresses, hostnames, UUIDs, certificates. They identify a real machine and site |
| The identity map | Says which original became which pseudonym. It holds every original |
| The sanitizer key | Seeds the pseudonyms; with it, a guessed original can be confirmed. A keyless run discards it |
| Raw captures and traces | All of the above, unsanitized |
| Snapshots | Account password digests, BIOS settings with their passwords, and a replaced certificate's key in clear |

## Threat model

- **A BMC malfunctions; it is not an adversary.** A broken BMC sends huge or endless bodies, malformed JSON, odd headers,
  links that loop, or nothing at all. tyto bounds every input by count and by bytes, gives up on a BMC that stops
  answering, parses strictly, reports in fixed words that never quote what it read, and logs out on every exit path.
- **The sanitizer's hard line is that no real secret leaks from realistic BMC output.** Input crafted to defeat it
  (tokens shaped like its markers, values built to slip past its recall, bodies built to burn its CPU) is out of scope.
- **A roost is trusted.** The site that runs it writes it. Its files are still read through one bounded, strict reader,
  so a mistake in one is refused with words that name the file, not misread.
- **The tool under test talks to the served node, and must not reach the operator API.** The operator API changes what
  the node answers, so a tool that can reach it can change its own test.
- **The operator is trusted.** tyto does not defend against someone who already controls the machine it runs on.

## Boundaries

- **Capture is read-only.** It sends GET and the session create and logout it needs; a guard refuses anything else
  before it is sent. Credential headers and the password field are redacted in what it writes, and the session is
  logged out on every exit path. It verifies the BMC's certificate, or holds it to a pin
  (`--tls-fingerprint`) that fixes which BMC it talks to; `--insecure` alone takes it unverified.
- **Record is not.** It relays what the client sends and writes each header verbatim, `Authorization`, `X-Auth-Token` and
  `Cookie` included, and stores bodies, passwords included. A raw trace holds the client's credentials until it is
  sanitized.
- **Served authentication.** A served node answers a GET of `/redfish`, `/redfish/v1`, `/redfish/v1/$metadata` and
  `/redfish/v1/odata` without credentials, and a session create; everything else needs an account. Accounts come from
  the file `--accounts` names, or the settings file's `accounts` key. A file readable by its group or others is
  accepted with a warning, so keep it at mode 0600. With none given, tyto generates one Administrator and writes its
  password nowhere but the `--inventory` file. No account ships with tyto. A node keeps the digest of a password a client
  sets, and where a bundle of its platform serves IPMI, whose logins need it, the password itself: in memory only, never in a
  log, the status or a snapshot.
- **Inventory file.** `serve --inventory` writes, for each node, its address, the first Administrator's user and
  password, and the serials, UUIDs and MACs it serves, to a file at mode 0600.
- **Operator token.** The operator API's token is read from `TYTO_ADMIN_TOKEN` only, never from a flag or a file, and
  must hold at least 16 bytes. Where it is not set and the operator listener is a loopback address or a unix socket,
  `serve` draws one and prints it once on standard output, never to a log: keep that output, and any file it is
  redirected to, to those who may steer the node. On any other address the token must be set.
- **Operator listener.** It binds loopback by default, or a unix socket (`unix:<path>`). Keep it off any network the
  tool under test can reach; the run's status reports exposure when it is not.
- **Raw output is marked.** An `UNSANITIZED` file marks it, and it comes off only as [data-path.md](data-path.md)
  describes. Serve refuses marked input. Output files are created readable by their owner alone, and only at a new
  path; inside a git work tree a raw output must be at a path git ignores.
- **Inputs.** tyto reads its own formats, and the two outside forms [concepts.md](concepts.md) names.
- **SimpleUpdate fetch.** A served node's SimpleUpdate makes the simulator GET the URL the client names, from the
  machine tyto runs on, within the bounds in [bounds.md](bounds.md#firmware-updates): redirects, head and image size,
  and time.
- **Event pushes.** A served node whose controller has the `event-service` capability posts each event to the
  destination a client subscribed, from the machine tyto runs on. A destination is an `http` or `https` address with no
  login in it. The push checks no certificate, takes no proxy, follows no redirect, and reads no more of the answer than
  [bounds.md](bounds.md#event-logs-and-the-event-service) says, keeping none of it.
- **Test CA.** `serve --test-ca` re-signs the attested parts under a root drawn from `--deployment-id` alone. Its keys are
  held in memory and never written, but anyone who knows the deployment's id can draw them, so trust the root only in a
  test.
- **Replaced certificates.** A controller with `certificate-replace` keeps the key a client gave it, in clear, in every
  snapshot until a factory default. Keep snapshot files as you would keep that key.

## Malformed-input rules

`CLAUDE.md` lists the rules. Their reasons: an error that echoes a BMC's bytes carries a real value into logs and bug
reports; a count cap alone once let a chain of large links exhaust memory; a second, unbounded parse path is a hole; a
session left open on a BMC is a leak of its own; and a run that removes more than it made can remove what it should
not.

## Before you share a capture

1. Read the sanitize report: counts, drops, what was kept in place, findings.
2. Run `tyto capture verify --in <output>` and check that it exits 0.
3. Confirm no `UNSANITIZED` marker remains in the directory (a trace output keeps it until `record verify` is clean).
4. Keep the identity map, the key file (if you gave one) and the raw capture out of what you share, and out of any git
   work tree. A run with no key throws its key away, so its pseudonyms cannot be matched or confirmed later; give
   `--key` only when you need the same pseudonyms across runs.
5. Search the output for your own site's names, domains and hostnames, which no generic rule can know; give the sanitizer
   a denylist of them.
6. Read the free text yourself. The sanitizer knows a credential by the member that holds it, by a name paired with it in an
   object, or by its own shape. One written in a log's message, in a command line, in a `name=value` text or in a list of
   arguments such as `MessageArgs` is not found, unless the same value also stands where it is known.
7. Share only what you have reviewed. A clean scan means no known shape was found, not that none is there.

A machine file that `tyto roost scaffold --machine` writes holds bodies copied from a sanitized capture, out of reach of
its report and of `capture verify`. Review it as you review the capture before you commit or share it.

A sanitized capture still shows, by design, what a tool under test needs and what identifies only a product: the
manufacturer, model, part numbers, firmware and software versions, and each MAC address's OUI, the vendor's prefix.

## Reporting a leak

If you find real data in a tyto output or in this repository, report it privately, through the repository's private
security advisories on GitHub, never in a public issue. Say where it is, what class it is (a serial, an address,
a credential, a name), its length and its shape. Never include the value: a report that quotes it spreads it. The same
rule holds for tyto's own errors, logs and test failures.
