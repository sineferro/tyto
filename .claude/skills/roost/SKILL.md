---
name: roost
description: Use before capturing a real BMC with tyto capture, handling what a capture wrote, or characterizing a machine
  into a roost. That work is roost's; this finds its skills, or says what holds without them.
---

# Capture and characterize with roost

tyto has roost's tools built in, under its own name. How to use them is in roost's skills, `capture-safely` and
`characterize-machine`. Find them in the roost that this tyto is built with:

```
ls "$(go list -m -f '{{.Dir}}' github.com/sineferro/roost)"/.claude/skills/*/SKILL.md
```

Read the one for the work, and follow it. The pages it names are in the same roost. It is written for the `roost` program:

| There | Here |
|---|---|
| `roost capture`, `roost record` | `tyto capture`, `tyto record` |
| `roost init`, `check`, `scaffold`, `gaps`, `pci` | `tyto roost init`, and so on |
| `ROOST_USER`, `ROOST_PASSWORD`, `ROOST_KEY`, `ROOST_ROOST` | `TYTO_USER`, `TYTO_PASSWORD`, `TYTO_KEY`, `TYTO_ROOST` |

A capability gap, a `# needs capability:` line of `tyto roost gaps --propose`, goes to the `add-capability` skill here.

## Without roost's skills

Where that finds nothing, work from the help of each command, `docs/reference/exit-codes.md` and
`docs/guides/characterize.md`, by these rules:

- Only read from the BMC. Sanitize by default: give `--roost`, and never `--raw` unless the user asks for a raw capture.
- The user and password stay in the environment: never in a flag, a file or the chat.
- Pin the certificate with `--tls-fingerprint`, once the user has confirmed it. Never pass `--insecure`, nor drop the pin to
  get past a mismatch, without the user's say.
- Never read, list, copy, upload or commit a raw capture, a staged output, anything marked `UNSANITIZED`, an identity map or a
  key. Describe a problem by file, JSON pointer, class and length, never by value.
- Read the exit code itself, never through a pipe, and look it up before the next step. After a refused login (11), do not try
  again: tell the user.
- An output may be shared only when `tyto capture verify` exits 0 and the user has read its report.
