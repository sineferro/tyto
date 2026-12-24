---
name: capture-safely
description: Capture a real BMC's Redfish service with tyto capture without leaking what it holds. Use before running
  tyto capture, capture sanitize or capture verify against a real machine, or when handling what such a run wrote.
---

# Capture a BMC safely

A capture of a real BMC holds real names, addresses, serials and secrets. `tyto capture` is roost's tool under tyto's
name, and roost's skill has the steps and what to do on each exit code. Read it before the run, in the release that tyto
is built with:

```
cat "$(go list -m -f '{{.Dir}}' github.com/sineferro/roost)/.claude/skills/capture-safely/SKILL.md"
```

It is written for the `roost` program. For `roost capture`, `roost init` and `roost check` read `tyto capture`,
`tyto roost init` and `tyto roost check`. For `ROOST_USER`, `ROOST_PASSWORD`, `ROOST_KEY` and `ROOST_ROOST` read
`TYTO_USER`, `TYTO_PASSWORD`, `TYTO_KEY` and `TYTO_ROOST`: tyto reads no variable that starts with `ROOST_`. The pages it
names are roost's too.

If you cannot read it, do not run a capture. These hold in any case:

- Only read from the BMC, and sanitize by default: `--roost`, never `--raw` unless the user asks for a raw capture.
- Never pass `--insecure`, nor drop `--tls-fingerprint` to get past a mismatch, without the user's say.
- Never read, list, copy, upload or commit a raw capture, a staged output, anything marked `UNSANITIZED`, an identity
  map or a key.
- The user and password stay in the environment: never in a flag, a file or the chat.
- An output is safe to share only when `tyto capture verify` exits 0 and the user has read its report.
