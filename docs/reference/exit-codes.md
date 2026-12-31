<!-- Generated from the code by go test ./internal/command -run '^TestReferences$' -update. Do not edit. -->

# Exit codes

A command's exit code says how its run ended. Codes 0 to 5 mean the same for every command: 0 success,
1 findings in what the run examined, 2 a usage error, 3 the upstream unreachable, 4 a refusal on a safety rule, 5 an
internal error. Codes 6 to 9 are only ever the code of a program a command runs. Codes from 10 are each command's own.
A command's `--help` lists the same codes.

## `tyto capture`

| Code | Meaning |
| ---- | ------- |
| 0 | complete and sanitized clean; the session deleted |
| 1 | complete, but the sanitized output has residual findings: it stays marked, see the report |
| 2 | usage or configuration error; nothing sent |
| 3 | target unreachable, a login answered with no 2xx, 401 or 403 or with a 2xx cut short, or its leaf certificate not pinned or not trusted |
| 4 | refused by policy: the safety guard tripped, a bug; or a --roost that is no roost |
| 5 | internal error |
| 10 | partial, not sanitized: stopped by the load contract, a request, runtime, log, body or line cap, a signal, a session the BMC dropped, or a write error |
| 11 | authentication failed: the login answered 401 or 403, a resource read before came to answer 401, or none could be read |
| 12 | complete, but the logout failed: a session may be left on the BMC |
| 13 | complete, but sanitizing did not finish: the raw capture is kept; run tyto capture sanitize |

## `tyto capture fill`

| Code | Meaning |
| ---- | ------- |
| 0 | the output is written, or the variables |
| 2 | usage error: a bad flag, value, map or path, or a filesystem the operator must fix |
| 5 | internal error |

## `tyto capture sanitize`

| Code | Meaning |
| ---- | ------- |
| 0 | clean; the marker was removed |
| 1 | residual findings: the output stays marked, see the report |
| 2 | usage error: a bad flag, key, input or path, or a filesystem the operator must fix; or stopped |
| 5 | internal error |

## `tyto capture tag`

| Code | Meaning |
| ---- | ------- |
| 0 | the tags are recorded |
| 2 | usage error: a bad flag, a capture that is not complete, or a path the operator must fix |
| 5 | internal error |

## `tyto capture verify`

| Code | Meaning |
| ---- | ------- |
| 0 | clean |
| 1 | residual findings, each named on standard error |
| 2 | usage error: a bad flag, input or path, or a filesystem the operator must fix |
| 5 | internal error |

## `tyto fw`

| Code | Meaning |
| ---- | ------- |
| 0 | done |
| 2 | usage error: a bad flag or argument |

## `tyto fw probe`

| Code | Meaning |
| ---- | ------- |
| 0 | done: the image's service root answered |
| 1 | the service root did not answer, the emulator did not start, the run was interrupted, or a file of --out could not be written at the end; the report is printed |
| 2 | usage error: a bad flag or file, or a directory that cannot be used |
| 5 | internal error, or the report could not be written to standard output |

## `tyto record`

| Code | Meaning |
| ---- | ------- |
| 0 | stopped cleanly |
| 2 | usage or configuration error; nothing sent |
| 3 | the upstream was never reached |
| 4 | a request was refused as a relay |
| 5 | internal error |
| 10 | a record was lost, or a connection past the cap was closed unread |
| 11 | the auth-failure limit was reached |
| 12 | the upstream's certificate changed mid-run |
| 13 | the drain cut a request in flight |

## `tyto record ipmi`

| Code | Meaning |
| ---- | ------- |
| 2 | usage error, an ipmitool that is not there, or a log that cannot be written; ipmitool is not run |
| any other | ipmitool's own |

## `tyto record sanitize`

| Code | Meaning |
| ---- | ------- |
| 0 | clean |
| 1 | residual findings: see the report |
| 2 | usage error: a bad flag, key, input or path, or a filesystem the operator must fix; or stopped |
| 5 | internal error |

## `tyto record summarize`

| Code | Meaning |
| ---- | ------- |
| 0 | reported |
| 2 | usage error, a trace that is not one the proxy writes, or one past 65536 endpoints or 1048576 connections |
| 5 | internal error: standard output could not be written |

## `tyto record verify`

| Code | Meaning |
| ---- | ------- |
| 0 | clean |
| 1 | a finding |
| 2 | usage error, or an output that is not what the trace and its stamp say |
| 5 | internal error |

## `tyto roost`

| Code | Meaning |
| ---- | ------- |
| 0 | done |
| 2 | usage error: a bad flag or argument, or a directory that is not there or cannot be used |
| 4 | the roost is refused |
| 5 | internal error |

## `tyto roost check`

| Code | Meaning |
| ---- | ------- |
| 0 | done |
| 2 | usage error: a bad flag or argument, or a directory that is not there or cannot be used |
| 4 | the roost is refused |
| 5 | internal error |

## `tyto roost compare`

| Code | Meaning |
| ---- | ------- |
| 0 | every set that lists captures serves what its primary capture holds |
| 2 | usage error: a bad flag or argument, a set the roost does not have, a roost with no set that lists captures, or a directory that is not there or cannot be used |
| 4 | the roost is refused, before anything is served |
| 5 | internal error |
| 10 | a set serves other than its capture holds |
| 11 | a set was not compared: its capture is not in this checkout, or no bundle serves it; no set compared differs |
| 12 | the capture of a served set stopped before it completed, or a read of its node failed; no set compared differs |
| 13 | a signal ended the run; the sets compared before it are reported |

## `tyto roost device`

| Code | Meaning |
| ---- | ------- |
| 0 | done |
| 2 | usage error: a bad flag, a part that the platform does not have, a directory that cannot be used, or a file of --with that cannot be read or put in |
| 4 | the roost or the start is refused, or the roost and --with lack what the file needs |
| 5 | internal error |

## `tyto roost gaps`

| Code | Meaning |
| ---- | ------- |
| 0 | the roost says all the capture shows, but for known answers |
| 1 | gaps were listed, or a capture that cannot be read was, among every capture; or a series differs from what it is held to |
| 2 | usage error: a bad flag, or a directory, capture, denylist or waivers file that is not there or cannot be used |
| 4 | a capture or the roost is refused |
| 5 | internal error: the capture could not be verified, or standard output could not be written |

## `tyto roost gpus`

| Code | Meaning |
| ---- | ------- |
| 0 | done |
| 2 | usage error: a bad flag, a part that the platform does not have, a directory that cannot be used, or a file of --with that cannot be read or put in |
| 4 | the roost or the start is refused, or the roost and --with lack what the file needs |
| 5 | internal error |

## `tyto roost init`

| Code | Meaning |
| ---- | ------- |
| 0 | done |
| 2 | usage error: a bad flag or argument, or a directory that is not there or cannot be used |
| 4 | the roost is refused |
| 5 | internal error |

## `tyto roost layout`

| Code | Meaning |
| ---- | ------- |
| 0 | done |
| 2 | usage error: a bad flag or argument, or a directory that is not there or cannot be used |
| 4 | the roost is refused |
| 5 | internal error |

## `tyto roost pci`

| Code | Meaning |
| ---- | ------- |
| 0 | done |
| 2 | usage error: a bad flag or argument, or a directory or listing that is not there or cannot be used |
| 4 | a listing, the layout or the roost is refused, or the layout is there already |
| 5 | internal error |
| 10 | with --against, the listings differ from the layout |

## `tyto roost scaffold`

| Code | Meaning |
| ---- | ------- |
| 0 | done |
| 2 | usage error: a bad flag, a directory, capture, denylist or waivers file that is not there or cannot be used, or a file that cannot be written |
| 4 | the capture or the roost is refused, or a file to write is there already |
| 5 | internal error: the capture could not be verified, or standard output could not be written |
| 13 | a signal ended the run; nothing was written, unless it says what it wrote could not all be removed |

## `tyto serve`

| Code | Meaning |
| ---- | ------- |
| 0 | stopped by a signal, or by the end of standard input |
| 2 | usage error: a bad flag, setting or address |
| 4 | the input is refused, or a file of credentials is open to its group or others |
| 5 | internal error |
