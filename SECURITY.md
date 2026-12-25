# Security

## Reporting

Report a vulnerability privately, through GitHub's private vulnerability reporting: "Report a vulnerability" on the
repository's Security tab. Please do not open a public issue for one.

## Supported versions

Only the latest release is supported. A fix goes into the next release.

## Scope

tyto is a test simulator for lab and CI use. It is not meant to be exposed to untrusted networks, and
the credentials a served node takes are the simulator's own, not a real BMC's.

A BMC is taken to be malfunctioning, not hostile. This is a vulnerability:

- What a malfunctioning BMC sent, held in a capture, exhausting or hanging a serve run.

`tyto capture`, `tyto record` and the sanitizer are roost's code. Report a real secret that survives sanitizing, or a fault
in how they treat a BMC, [there][roost: SECURITY.md]. A tyto binary has the sanitizer of the roost release it was built with,
so a fix there reaches `tyto capture` with the next release of tyto; `roost` itself has it at once.

These are not vulnerabilities:

- Attacks on a served node itself.
- A served node fetching an update image, or pushing an event to a subscriber, without verifying the other end's
  certificate. A BMC does not verify it either, and the node does as a BMC does.

[roost: SECURITY.md]: https://github.com/sineferro/roost/blob/main/SECURITY.md
