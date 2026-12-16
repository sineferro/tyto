# Security

## Reporting

Report a vulnerability privately, through GitHub's private vulnerability reporting: "Report a vulnerability" on the
repository's Security tab. Please do not open a public issue for one.

## Supported versions

Only the latest release is supported. A fix goes into the next release.

## Scope

tyto is a test simulator and capture tool for lab and CI use. It is not meant to be exposed to untrusted networks, and
the credentials a served node takes are the simulator's own, not a real BMC's.

A BMC is taken to be malfunctioning, not hostile. These are vulnerabilities:

- A real secret that survives into a sanitized capture of realistic BMC output.
- A malfunctioning BMC exhausting or hanging a capture, record or serve run: huge or endless bodies, malformed
  responses, hangs.
- `tyto capture` or `tyto record` checking a BMC's certificate less than their flags say.

These are not:

- Input crafted to defeat the sanitizer.
- Attacks on a served node itself.
- A served node fetching an update image, or pushing an event to a subscriber, without verifying the other end's
  certificate. A BMC does not verify it either, and the node does as a BMC does.
