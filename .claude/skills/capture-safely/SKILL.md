---
name: capture-safely
description: Capture a real BMC's Redfish service with tyto capture without leaking what it holds. Use before running
  tyto capture, capture sanitize or capture verify against a real machine, or when handling what such a run wrote.
---

# Capture a BMC safely

A capture of a real BMC holds real names, addresses, serials and secrets. These steps keep them on the machine where
the capture was taken. The full guide is `docs/guides/capture.md`; the exit codes are in
`docs/reference/exit-codes.md`.

## Rules

- **Read-only.** `tyto capture` only reads: it sends GETs, creates its session and deletes it, and its guard refuses
  anything else (exit 4). Never send a write to the BMC by other means while capturing, and never point
  `tyto record --intent write` at it unless the user asked for writes.
- **Sanitized by default.** Run `tyto capture` with `--roost` (or `TYTO_ROOST`) and `--key`. The run sanitizes what it
  recorded and puts the clean result in the roost's `captures/sanitized/`.
- **Raw only when asked.** Use `--raw` only when the user explicitly asks for an unsanitized capture. Never add it to
  make a refusal go away.
- **Never read raw data.** Do not read, list, grep, copy or upload a raw capture, a staged output, a directory holding
  an `UNSANITIZED` marker, an identity map (`--emit-map` output) or the key file. Describe a problem by file, JSON
  pointer, class and length, never by value.
- **Never commit a capture,** raw or sanitized, and never move one into a git work tree's tracked files. Sanitized
  data is shared only after its owner approves it.
- **Credentials stay in the environment.** The BMC's user and password come from `TYTO_USER` and `TYTO_PASSWORD`,
  never from a flag or a file. If the user has exported them, use them as they are; never ask for the password in
  chat, write it into a command line or print it. Give the roost as `--roost`, and a key, when there is one, as
  `--key`.
- **Unset what a command does not read.** Every tyto command refuses, with exit 2, a `TYTO_` variable it does not
  read, `tyto capture` too: unset `TYTO_ADMIN_TOKEN` and `TYTO_ROOST_REVISION` for it. Run every other command under
  `env -u TYTO_USER -u TYTO_PASSWORD -u TYTO_KEY -u TYTO_ROOST -u TYTO_ADMIN_TOKEN -u TYTO_ROOST_REVISION`, written
  `env -u ...` below.

## Steps

1. Check the roost exists: `env -u ... tyto roost check <roost>`
   exits 0. Run with no key unless the user names a key file: the run then draws a key of its own and discards it.
   A key the user names must be a 32-byte file readable by its owner alone, outside any git work tree. Never make
   one in a repository.
2. Capture:

   ```
   tyto capture --target https://<bmc> --tls-fingerprint <sha256> --label <label> --roost <roost> [--key <key>]
   echo "exit $?"
   ```

   with `TYTO_USER` and `TYTO_PASSWORD` already in the environment. Without them, and with no terminal to ask on, the
   run exits 2; tell the user to export them.

   Pin the fingerprint the user confirmed for the BMC. With none yet, run without `--tls-fingerprint`: a self-signed
   certificate is refused with exit 3 before any request, and the run logs its `leafSha256` (step 3).

   Read the exit code directly, never through a pipe: `tyto capture ... | tail` reports the exit code of `tail`.
3. Act on the exit code:
   - **0**: complete and sanitized clean. Go on to step 4.
   - **1**: the sanitized output has residual findings. It stays marked, staged in `captures/raw/<name>.sanitized/`.
     Do not share it. Tell the user where the report is and how many findings it lists.
   - **2**: usage error; nothing was sent. Fix the command line and run again.
   - **3**: the BMC was unreachable, or its certificate was not trusted or not the pinned one. The run logs the
     certificate's `leafSha256`: give it to the user to check against the BMC, and pin it only once they confirm.
     Never pass `--insecure`, nor drop `--tls-fingerprint` to get past a mismatch, without the user's say.
   - **10**: the run stopped partway (a cap, a signal, the BMC's load). Nothing was sanitized. Resume it with
     `--resume <raw dir> --target <the same target>`, `--key <key>` again if the first run had one, and a raised
     cap if a cap stopped it.
   - **11**: the credentials were refused. Do not retry in a loop; tell the user.
   - **12**: the logout failed, so a session may be left on the BMC. Tell the user; the capture is sanitized all the
     same.
   - **13**: sanitizing did not finish. Run `tyto capture sanitize --in <raw dir> [--key <key>] --roost <roost>`,
     under `env -u ...`, adding `--rules` with the family's rule files and any the run named.
   - **4 or 5**: stop and tell the user.
4. Verify the sanitized output, and read its exit code:

   ```
   env -u TYTO_USER -u TYTO_PASSWORD -u TYTO_KEY -u TYTO_ROOST -u TYTO_ADMIN_TOKEN -u TYTO_ROOST_REVISION \
       tyto capture verify --in <roost>/captures/sanitized/<name> --roost <roost>
   echo "exit $?"
   ```

   0 is clean. 1 means findings, named by file and pointer on standard error: report them by place, not by value.
   2 means a rule file differs from the one the report lists. The output is safe to share only when verify exits 0
   and the user has read the report, `<name>.sanitize-report.json` beside it.
5. Report what you did: the exit codes, where the sanitized output and its report are, and that the raw capture stays
   in the roost's `captures/raw/`, git-ignored.
