<!-- Generated from the code by go test ./internal/command -run '^TestReferences$' -update. Do not edit. -->

# CLI reference

Every command's `--help`, as the binary prints it. Flags are command-line spellings; the
settings each command also reads from its `--config` file and the environment are in [config.md](config.md),
and its exit codes in [exit-codes.md](exit-codes.md).

The commands `capture`, `record` and `roost init` are those of [roost](https://github.com/sineferro/roost), where their
code and their guides are.

## `tyto`

```text
usage: tyto capture [flags], tyto capture sanitize|fill|tag|verify [flags], tyto record [flags], tyto record verify|sanitize|summarize|ipmi [flags], tyto serve [flags], tyto roost init|check|compare|scaffold|gaps|pci|layout|device|gpus [flags], tyto fw probe [flags], or tyto --version

All of these are off unless set. Nothing is sent to anybody without them.
  TYTO_TELL        the URL that is told how the program ended, http:// only for a loopback address
  TYTO_TELL_TOKEN  the bearer token for it
  TYTO_TELL_CA     a PEM file to trust for that URL, in place of what the system trusts
  TYTO_SENTRY_DSN  the DSN of a Sentry, which gets crashes and internal errors, without their words
  TYTO_SENTRY_ENVIRONMENT  program, lab or test
  TYTO_PROFILES    yes: Go's profiles at /debug/pprof/ of the operator API, for its full token alone
Behind another init in a container (docker run --init, a shell) nobody is told: leave that init out.

Usage:
  tyto [flags]
  tyto [command]

Available Commands:
  capture     Record a BMC's Redfish service and sanitize the capture
  completion  Generate the autocompletion script for bash, zsh or fish
  fw          Work with a controller's firmware image
  help        Help about any command
  record      Record a Redfish client's traffic to a BMC
  roost       Make, check or compare a roost
  serve       Serve a simulated node
  version     Print the version of this build

Flags:
  -h, --help[=true|false]      help for tyto
      --version[=true|false]   print the version of this build, then the format it reads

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
settings are keys of the file alone, with no flag: ca, interval, timeout, max-body, log-pages, log-entries, max-members, max-links, max-link-bytes, pass2-delay, denylist, waivers, keep-logs. These limits are fixed and no setting:
backoff-base, backoff-cap, retries, error-run, relogin-window, latency-factor, health-fails, max-unhealthy, probe-timeout, pass2-changes. The environment sets TYTO_ROOST and TYTO_KEY, as --roost and --key do, and the
credentials alone. Durations are Go durations (250ms, 5m), counts decimal integers, and a boolean
given in the file is one of 1, t, T, TRUE, true, True, 0, f, F, FALSE, false or False.

The credentials come from TYTO_USER and TYTO_PASSWORD. One unset is asked for when standard input and
standard error are both terminals, and is a usage error otherwise.

A TYTO_ variable that no command of tyto reads is refused, naming it, so that a misspelt one is not
dropped without a word; those that begin TYTO_TEST_ belong to the tests and are not.

Exit codes:
  0   complete and sanitized clean; the session deleted
  1   complete, but the sanitized output has residual findings: it stays marked, see the report
  2   usage or configuration error; nothing sent
  3   target unreachable, a login answered with no 2xx, 401 or 403 or with a 2xx cut short, or its leaf certificate not pinned or not trusted
  4   refused by policy: the safety guard tripped, a bug; or a --roost that is no roost
  5   internal error
  10  partial, not sanitized: stopped by the load contract, a request, runtime, log, body or line cap, a signal, a session the BMC dropped, or a write error
  11  authentication failed: the login answered 401 or 403, a resource read before came to answer 401, or none could be read
  12  complete, but the logout failed: a session may be left on the BMC
  13  complete, but sanitizing did not finish: the raw capture is kept; run tyto capture sanitize

Usage:
  tyto capture [flags]
  tyto capture [command]

Available Commands:
  fill        Write a sanitized capture again with values of your own
  sanitize    Make a capture directory safe to share
  tag         Record the named states, the unit and the family a complete capture directory shows
  verify      Run the residual scan alone over a sanitized capture directory, IPMI dumps or in-band output

Flags:
      --auth string              session or basic (default "session")
      --config string            YAML file of flag values
      --controller string        the controller's role (default "bmc")
      --family string            the platform family, of the roost or built in: its seeds are added and its relay systems named
  -h, --help[=true|false]        help for capture
      --insecure[=true|false]    take the target's certificate unverified when nothing pins it
      --key string               a file of 32 random bytes, private to its owner, outside any git work tree; optional: without it the run draws a key and throws it away, so its pseudonyms cannot be matched later
      --label string             the label of the run, one path element; required
      --max-requests count       requests after which the run stops (default 50000)
      --max-runtime duration     time after which the run stops (default 2h)
      --no-probes[=true|false]   send no probe
      --note string              an operator note
      --only string              the part of the service to capture: paths under /redfish/v1, comma-separated, each with all under it; a segment that is * stands for any one, and a path with a query is that one answer
      --out string               the output directory: the sanitized capture, or with --raw the raw one; default: in the roost
      --pass2 string             what the second pass fetches again: default, all or none (default "default")
      --raw[=true|false]         write the raw capture only, and sanitize nothing
      --resume string            a capture directory to go on with; --target is required with it, and only --max-requests, --max-runtime, --tls-fingerprint, --insecure, --roost, --key, --rules, --out, --raw and --config may be given beside them
      --roost string             the roost the run is for; read on each run, never recorded in the capture
      --rules string             names of rule files, embedded in the binary or in the roost's sanitizer directory, comma-separated; base is always applied; those the --family file names come first
      --state string             the named states the capture shows, comma-separated: at most 8 ids of lower-case words joined by hyphens
      --target string            https://host[:port] of the BMC; required
      --tls-fingerprint string   SHA-256 of the expected leaf certificate, in hex, colons allowed
      --unit string              the opaque label of the unit the capture is of: lower-case, at most 32 characters

Use "tyto capture [command] --help" for more information about a command.
```

## `tyto capture fill`

```text
Write a sanitized capture again with values of your own for its MAC addresses, serial numbers, names and
addresses, so that it reads as the capture of a machine that you make up. The map that capture sanitize writes beside its
output, <output name>.sanitize-map.jsonl, says what each one is, by a name such as gpu1.serial, and where it stands. The new
value stands at all of those places, in the notation and the base64 that each has, in paths and links too, and what follows from
it is mended: lengths, hashes, certificates, an IPv6 address that is made from a MAC address.

Begin with --print-variables, which writes a YAML file of every variable and what it is now, and change that:

  tyto capture fill --in DIR --print-variables > values.yaml
  tyto capture fill --in DIR --values values.yaml --out NEW

What the file leaves out stays as it is, or with --key is drawn anew. A value that its variable does not take, a name that the
map does not have, two variables that would become the same, and a map of another capture are refused, and nothing is written.
The new capture has a map and a report of its own beside it, so it can be verified, and filled again.

Do not give the values of a real machine to a capture that you share: they are then in it, and in its map.

Exit codes:
  0   the output is written, or the variables
  2   usage error: a bad flag, value, map or path, or a filesystem the operator must fix
  5   internal error

Usage:
  tyto capture fill [flags]

Flags:
  -h, --help[=true|false]              help for fill
      --in string                      a sanitized capture directory or directory of IPMI dumps or of in-band output; required
      --key string                     a file of 32 random bytes, private to its owner, outside any git work tree, from which the variables that --values leaves out are drawn anew; without it they stay
      --map string                     its map; default: <name of --in>.sanitize-map.jsonl beside it
      --out string                     the output, a new path; required but with --print-variables
      --print-variables[=true|false]   write the variables and what each is now as a file for --values, and nothing else
      --values string                  a YAML file with the values of variables of the map; required but with --print-variables
```

## `tyto capture sanitize`

```text
Make a capture directory, a directory of IPMI dumps or one of in-band output safe to share.

In-band output is what tools print as root on a server's own operating system: lspci, lspci -vvv, lshw -json,
dmidecode, and find /sys/devices. A directory of one machine's holds a file for each, named lspci, lspci-vvv, lshw.json,
dmidecode and sys-devices, or --tools says which file is whose. The output has the tools' names. What no reader knows is
redacted, and the report's unread member says how much of what shape. The kept member of a clean run's lists the texts that
came through, for a person to read. Sanitize the machines of a fleet with one --key; two of them may by chance get one MAC
address, IP address or serial number, so equal ones in two outputs prove nothing.

The output is written marked, scanned where it is written, and loses its marker only when the run finds nothing.
With --out it is written there. Without it a roost is needed, from --roost or TYTO_ROOST: the output is staged as
<input name>.sanitized under the roost's captures/raw/, and a clean one is moved with its report to the roost's
captures/sanitized/<input name>/, while one with findings stays staged, marked, and the run says where. --roost is
ignored when --out is given. A --metrics-out output is marked by the file beside it named for it with .UNSANITIZED
added, which comes off with the output's marker. Inside a git work tree --out, --report, --trace-out and
--metrics-out must be paths git ignores, or the run is refused.

SIGINT (Ctrl-C), SIGTERM or SIGHUP stops a run before its output is whole, exit 2, and the run takes back all that it wrote;
a second signal ends it at once, and what it wrote stays: remove it.

A flag can also be set under its name in the --config YAML file, and a flag beats the file; TYTO_KEY and TYTO_ROOST
name the key file and the roost as --key and --roost do. These settings are keys of the file alone, with no flag: waivers, keep-logs, replace-oui, time-shift, drop-etags, max-input, max-body.

Exit codes:
  0   clean; the marker was removed
  1   residual findings: the output stays marked, see the report
  2   usage error: a bad flag, key, input or path, or a filesystem the operator must fix; or stopped
  5   internal error

Usage:
  tyto capture sanitize [flags]

Flags:
      --config string        YAML file of flag values
      --denylist string      a file of words the residual scan reports, one per line
  -h, --help[=true|false]    help for sanitize
      --in string            a capture directory or directory of IPMI dumps or of in-band output; required
      --key string           a file of 32 random bytes, private to its owner, outside any git work tree; optional: without it the run draws a key and throws it away, so its pseudonyms cannot be matched later
      --metrics string       an exporter /metrics file taken with the input, sanitized with the same mapping
      --metrics-out string   the metrics file's output, a new file; required with --metrics
      --out string           the output, in the input's form; default: staged in the roost and moved into it when clean
      --report string        the report file; default <output name>.sanitize-report.json beside the output; inside a git work tree it must be git-ignored
      --roost string         the roost a default output goes into, required without --out, and whose sanitizer directory holds the rule files --rules names
      --rules string         names of rule files, embedded in the binary or in the roost's sanitizer directory, comma-separated; base is always applied
      --tools string         the files of --in that hold in-band output, each as FILE=TOOL, comma-separated, where TOOL is lspci, lspci-vvv, lshw.json, dmidecode or sys-devices; default: the files that have a tool's name
      --trace string         a recorded trace directory taken with the input, sanitized with the same mapping
      --trace-out string     the trace's output, a new directory; required with --trace
```

## `tyto capture tag`

```text
Record the named states, the unit and the family a capture shows, after it was taken, as tyto capture
--state, --unit and --family do when it is taken. At least one of --state, --unit and --family is required.

The states replace any the capture records, the unit any unit and the family any family; a flag not given leaves what the
capture holds. The unit is an opaque label: it follows the same rules as a unit a roost's controller set lists. The family
is the one the tools read the capture as: one that records none, or the wrong one, is given it this way before they do.
With no roost to look in, tag holds the family to the form of a family's name alone: a tool that reads the capture
refuses one that is neither in its roost nor built in. Only capture.json changes. A
sanitized capture is tagged in place: capture verify reads the report beside it for its rules alone, so a late tag
changes nothing it holds the capture to, and it scans the states, the unit and the family as it scans every member. A
roost that lists the capture holds its tags to what it records.

Exit codes:
  0   the tags are recorded
  2   usage error: a bad flag, a capture that is not complete, or a path the operator must fix
  5   internal error

Usage:
  tyto capture tag [flags]

Flags:
      --family string       the family the capture is read as, in place of any it records
  -h, --help[=true|false]   help for tag
      --in string           the capture directory, raw or sanitized, which must be complete; required
      --state string        the states the capture shows, comma-separated, in place of any it records
      --unit string         the opaque label of the unit the capture is of, in place of any it records
```

## `tyto capture verify`

```text
Run the residual scan alone over a sanitized capture directory, directory of IPMI dumps or one of
in-band output, as capture sanitize scans what it writes. Nothing is written. A directory of in-band output that holds any
other file is refused, and one that still holds its UNSANITIZED marker exits 1, as the run that wrote it had findings.

With the report beside the output, <output name>.sanitize-report.json, the rule files it lists are applied, and --rules,
if given, must name the same files in the same order. The run exits 2, naming the first file that differs, when a name
or a file's digest is not the one the report lists. Without the report it says so, holds no file to a digest,
and says that it cannot vouch for the output and what it checked: the exit code is the scan's alone. A MAC address in the form of
a pseudonym is a finding when the report does not list it among those the run wrote; with no list verify says that it cannot
tell, but one in a schema or a registry, which no rule reads, is a finding then too. TYTO_ROOST names the roost whose sanitizer
directory holds them, as --roost does.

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
      --in string           the sanitized output: a capture directory or directory of IPMI dumps or of in-band output; required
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

## `tyto fw`

```text
Work with a controller's firmware image.

Exit codes:
  0   done
  2   usage error: a bad flag or argument

Usage:
  tyto fw [flags]
  tyto fw [command]

Available Commands:
  probe       Boot a firmware image and report what it wanted

Flags:
  -h, --help[=true|false]   help for fw

Use "tyto fw [command] --help" for more information about a command.
```

## `tyto fw probe`

```text
Boot a controller's firmware image in an emulator, with no machine behind it, and report what it wanted.

The image is run as a node runs an emulated controller: in the emulator's sandbox unless --no-sandbox, with no route
out, its console drained and, where the emulation file names lines, every one at rest but standby-good, which is held
asserted. It is watched until 60s after its service root first answers, or until --within; where the service answered,
it runs on while its in-band interfaces are asked, and is then stopped. The report says how far the boot got (loader,
kernel, init, login, redfish) and when, the furthest stage and the stage at the end, how long the console had then been
silent (where it was silent for 60s or more at the loader's stage, that the boot stopped there or its kernel writes to
another console), the restarts, the units that failed to start or were started again once started, the GPIO lines the
console says were not found, the lines the image's own device trees name, by controller (a serial GPIO controller or an
I2C expander is one tyto cannot wire), the inputs of the main GPIO controller the firmware watches for edges (a
power-good line, where it is there), the host's I/O ports it watches for POST codes, the pins of the main GPIO
controller the firmware drove and how often each was seen to change (a pin that toggles is no power line), and the I2C
addresses nothing answered, where the emulator traces them with its log backend, each with the kernel driver the console
says took it: one of a fixed list of names, "another driver", or "no driver on the console" for one a program asked for,
as a scan of the bus does. Of the console it quotes those names alone. Where the emulation file names espi, the channels
of that bus the firmware readied are listed. Once the service answered, each KCS channel and the SSIF the emulation file
names is then asked for the device id, each for at most 90s and within --within: a KCS channel waits up to a minute for
the start of the answer, and the SSIF is sent the request again where the firmware gave none, as a host does. The report
says per channel how it did. The stages, restarts, units and drivers it reports take in the time of the asks too.

The report is printed, followed by an emulation file as far as the run tells; --out keeps both, as report.txt and
emulation.yaml, with the console in console.log (its first 4 MiB). Where the emulator ended or did not start, its own
last messages go to standard error and follow the report in report.txt. Nothing in --out is overwritten, and a run
directory that an ended probe left in --out is removed. An interrupt stops the run, and the report is still printed. The
run directory, under --out or else the temporary directory, holds a unix socket, so that path must be short. It holds the
drives too, each flash written in full and the pieces of each eMMC drive copied with their zeros left as holes, so it takes
the flashes' size in disk and what the pieces hold that is not zero. An image that boots from eMMC needs an emulation
file that puts it on an eMMC drive, after a blank boot flash of the board's flash size. The run leaves out the parts of
a given emulation file that need the platform tree around them, its pmbus, pldm and cpld-config parts, its held flashes and
the chipset's, and the report lists each by kind and place; the printed file still holds them.

Exit codes:
  0   done: the image's service root answered
  1   the service root did not answer, the emulator did not start, the run was interrupted, or a file of --out could not be written at the end; the report is printed
  2   usage error: a bad flag or file, or a directory that cannot be used
  5   internal error, or the report could not be written to standard output

Usage:
  tyto fw probe [flags]

Flags:
      --emulation FILE            an emulation file whose recipe lays the image out and wires the board; without it the image is whole at 0 of one flash of its size, with one network port
      --emulator QEMU             the emulator program (default qemu-system-arm)
  -h, --help[=true|false]         help for probe
      --image FILE                the firmware image; required
      --machine TYPE              the emulator's machine type for the image's board; required
      --memory SIZE               the machine's memory, as 512MiB; the machine's own by default
      --no-sandbox[=true|false]   run the emulator outside its sandbox, which leaves the firmware's system calls unfiltered: for macOS, the BSDs and a program built without seccomp
      --out DIR                   where the report, the emulation file and the console are left
      --within duration           stop the firmware this long after its start, at most 30m (default 5m0s)
```

## `tyto record`

```text
Record a Redfish client's traffic to a BMC, passed through unchanged.

Listens on loopback with a certificate made for the run, whose fingerprint is logged on standard error at
start, and relays to --upstream. SIGINT, SIGTERM or SIGHUP stops accepting and gives what is in flight --drain to
finish; a second signal cuts it at once, and a third ends the run without waiting for the trace's writes.

A flag can also be set under its name in the --config YAML file, and a flag beats the file. These settings are keys of the
file alone, with no flag: path-rules, ca. These limits are fixed and no setting: max-auth-failures, drain. --insecure-upstream is a flag alone. No
environment variable is read.

A TYTO_ variable that no command of tyto reads is refused, naming it, so that a misspelt one is not dropped without a
word; those that begin TYTO_TEST_ belong to the tests and are not. tyto record ipmi refuses none: it passes the
environment to ipmitool.

Exit codes:
  0   stopped cleanly
  2   usage or configuration error; nothing sent
  3   the upstream was never reached
  4   a request was refused as a relay
  5   internal error
  10  a record was lost, or a connection past the cap was closed unread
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
      --intent string                    read-only or write; required. It is stated and not enforced: record verify lists the writes of a read-only run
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
0600 and must be a private regular file. ipmitool then takes this command's place, with the arguments, environment and
standard streams unchanged: a signal sent to the command reaches it, and its exit code is the command's.

Exit codes:
  2   usage error, an ipmitool that is not there, or a log that cannot be written; ipmitool is not run
  else ipmitool's own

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
output keeps its marker and is stamped when the run finds nothing; tyto record verify then removes the marker. A
metrics output is one file, marked by the file beside it named for it with .UNSANITIZED added, which the run removes
only when it finds nothing: a run with findings leaves both. Inside a git work tree each output, and a --report, must be a
path git ignores, or the run is refused.

SIGINT (Ctrl-C), SIGTERM or SIGHUP stops a run before its output is whole, exit 2, and the run takes back all that it wrote;
a second signal ends it at once, and what it wrote stays: remove it.

A flag can also be set under its name in the --config YAML file, and a flag beats the file; TYTO_KEY and TYTO_ROOST name
the key file and the roost as --key and --roost do. The roost is read for the rule files --rules names only. These
settings are keys of the file alone, with no flag: denylist, waivers, keep-logs, replace-oui, time-shift, max-input, max-body.

Exit codes:
  0   clean
  1   residual findings: see the report
  2   usage error: a bad flag, key, input or path, or a filesystem the operator must fix; or stopped
  5   internal error

Usage:
  tyto record sanitize [flags]

Flags:
      --config string        YAML file of flag values
  -h, --help[=true|false]    help for sanitize
      --key string           a file of 32 random bytes, private to its owner, outside any git work tree; optional: without it the run draws a key and throws it away, so its pseudonyms cannot be matched later
      --metrics string       an exporter /metrics file
      --metrics-out string   the metrics file's output, a new file; required with --metrics
      --report string        the report file; default <output name>.sanitize-report.json beside the output; inside a git work tree it must be git-ignored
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
  5   internal error: standard output could not be written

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
its stamp hashed it. Of a trace with no stamp verify says that it cannot vouch for it and what it checked, and the marker
stays; the exit code is the scan's. A MAC address in the form of a pseudonym is then a finding, unless the report beside the
trace, <trace directory>.sanitize-report.json, lists it among those the run wrote. In a registry or a JSON
schema it is so of a trace with a stamp too.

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
Make, check or compare a roost: a directory laid out to hold one site's characterization data beside its
captures. capture and serve take one with --roost.

  roost.yaml            marks the directory a roost
  .gitignore            keeps captures/raw/ and captures/sanitized/ out of the roost's history
  families/<name>.yaml  a family: one of the built-in baselines, and what the family supplements it with, and the sanitizer
                        rule files its captures apply
  sanitizer/<name>.yaml a sanitizer rule file, which may only make sanitizing stricter
  waivers/<capture>.jsonl
                        the waivers a sanitized capture's report is verified with, as it was sanitized with them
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
  compare     Prove that what tyto serves of a roost is what was captured
  device      Print cuckoo's file of a part that a guest lists
  gaps        List what a capture shows that the roost does not say
  gpus        Print owlet's file of the GPUs of a machine
  init        Make a directory a roost
  layout      Print where things are in a machine, a rack or a hall
  pci         Write a platform's PCI layout from listings, or compare them with it
  scaffold    Write a platform tree from a sanitized capture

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
names a tool the roost lacks, or checks what the tool's output cannot give, is refused. Each recipe of an emulation
file that asks for what tyto cannot play, and each IPMI command of a scenario under a cipher suite that tyto does not
serve, is refused with the file and the pointer, whether or not a node would emulate. Nothing outside the layout is
read but the sanitized captures the platform trees name, one at a time, within a byte budget for them all, and of every
other sanitized capture its capture.json, for the sanitizer's stamp; a tree whose capture the checkout does not hold is
listed, one line for its set, and the check goes on.
--roost or TYTO_ROOST may name the roost in place of DIR.

A roost that passes is named first on standard output, as "roost sha256:<hex>": the SHA-256 of its tracked content,
roost.yaml and every file and link under families, goldens, machines, platforms, sanitizer, scenarios and tools, by
name and bytes, dotfiles left out but in a tool's sources. captures and anything else beside the layout are not
tracked content. --roost-revision, or TYTO_ROOST_REVISION, adds " revision <label>": an opaque label, such as the
version control revision a make target fills in; check runs no version control itself.

Exit codes:
  0   done
  2   usage error: a bad flag or argument, or a directory that is not there or cannot be used
  4   the roost is refused
  5   internal error

Usage:
  tyto roost check [DIR] [flags]

Flags:
  -h, --help[=true|false]       help for check
      --roost string            the roost; the working directory by default (default ".")
      --roost-revision string   an opaque label of the roost's revision, shown beside its digest; at most 128 bytes of printable ASCII, with no space; none when empty
```

## `tyto roost compare`

```text
Prove that what tyto serves of the roost at DIR, the working directory by default, is what was captured.
The roost is checked first, as roost check checks it, and refused before anything is served. Then each set whose file
lists captures, or each that --set names, is served as tyto serve serves its tree: its primary capture, the first it
lists, at the first bundle whose exposing controller takes its templates from the set, on loopback alone, with its time
held at the first whole second past the instant the capture shows, however long the crawl takes: the capture's start, or
the latest metric report entry Timestamp it holds where that is later. On that second the model samples every signal
the tree states, so one that the capture shows and whose definition reads other than was captured is a difference. A
signal that draws with noise, or reads one that does, is taken to read as captured where its range reaches that; a
range that cannot give what was captured is a difference. A counter goes on from what was captured, so its rate is not
compared. A reading captured at another value than the sensor it repeats, as one read a moment later is, is held to
neither. The other captures a set lists are not compared, since no start serves them, but a machine beside a sanitized
capture is looked through for collections that it holds cut short. tyto's own capture crawls the served node into a
private directory it removes, under the crawl caps the capture records (a capture that records no member cap followed
every member), from the family's seeds and each path the capture holds that none of its answers links, which a seed
its family named when it was taken reached, and what it read is held to the capture the node was built from: every
answer as captured, but for what is live state: its Date, a DateTime that shows the controller's clock, where both are
dates of one form, the session and account collections' members, a metric report's times, and the ETag and length that
move with them. A read with a query, such as a page of a collection, is held to the capture's answer to that same
query, in any spelling serve answers alike. A body that came content-coded is held decoded, as tyto's capture writes
it, and its coding as its Content-Encoding header; its length, which coding it again moves, is not compared. Nor is
the framing of an answer either side gave chunked alone, a Transfer-Encoding of chunked and the Content-Length: they
are the transport's, which a client reads either way, and a node frames every answer by its length. Another transfer
coding, and an answer framed both ways, are not the transport's, and are compared. A set is named
<tree>/<controller>/<level>, as its file under platforms/<tree>/controllers/ is.
--roost or TYTO_ROOST may name the roost in place of DIR.

Each set gets a line: "same"; "not compared" and why: its capture is not in this checkout, no bundle serves it, or the
capture of the served node stopped, and the reason it stopped; or its differences counted by class, then one line each,
at most 200: the resource's path and query, the class and, for a header, its name, for a body, a JSON pointer. No value
of either side is shown.

  failed     a read got no whole answer: the crawl's, and three more of it by its path. Nothing is held to it, so
             it says nothing of what is served. What only its links reach is read by its path, and is missing where that
             answers 404 and the capture holds another status
  missing    the capture holds an answer that another links, a page's included, and the crawl never read it
  extra      the crawl read a path the capture never held, and was answered other than 404
  query      the crawl read a query of a path the capture holds, and the capture never held that query
  unsteady   a path the capture never held was answered otherwise when read again
  status     the status
  header     a header, by its name; with none, the same headers in another order
  value, type, presence, length
             a member of the body, at its pointer
  more       changes of one body past the first 64
  form       the bodies' bytes differ where their JSON does not, or one of them is no JSON
  outside    what was captured lies outside the range a signal of the tree draws from: the line names the tree's
             hardware.yaml, and the pointer to the signal's definition in it
  cut        a machine that the set lists beside its sanitized capture lists fewer members of the collection than belong to
             it by its own count or next page, and the capture lists more: the line names the machine's file

It proves that served equals captured, and nothing of the hardware the capture was taken from.

Exit codes:
  0   every set that lists captures serves what its primary capture holds
  2   usage error: a bad flag or argument, a set the roost does not have, a roost with no set that lists captures, or a directory that is not there or cannot be used
  4   the roost is refused, before anything is served
  5   internal error
  10  a set serves other than its capture holds
  11  a set was not compared: its capture is not in this checkout, or no bundle serves it; no set compared differs
  12  the capture of a served set stopped before it completed, or a read of its node failed; no set compared differs
  13  a signal ended the run; the sets compared before it are reported

Usage:
  tyto roost compare [DIR] [flags]

Flags:
  -h, --help[=true|false]   help for compare
      --roost string        the roost; the working directory by default (default ".")
      --set string          the sets to compare, comma-separated, each <tree>/<controller>/<level>; every set that lists captures, by default
```

## `tyto roost device`

```text
Print the file by which cuckoo serves a part of the machine, such as a GPU, as a device that a guest's PCI bus
lists and that does nothing: its kind ListedDevice. The part is one of the platform's hardware.yaml that a function of the
platform's PCI layout names, at the bundle given and of the computer that the BMC powers.

  from the roost   the part's name; the ids, the class, the subsystem, the revision, the best link and the trained link of its
                   function; and with --machine the serial number that the part has in that machine
  from --with      whatever else the file may hold, as pci.memory and vpd, which no roost has. The best link, pci.maxLink, is
                   required, and comes from here where the layout does not say it

A subsystem or a revision that the layout does not say is left out, and so is a trained link that was down when it was listed.
Of a part with several functions the file is of the one with the lowest address that is no bridge, as such a device has one
function, and says how many are left out.

--with names a YAML file with members as the file is to have them. They are put in as they are written. One that comes from
the roost is refused there.

The platform is started as tyto serve starts it, without a listener, and refused as serve refuses it.

Exit codes:
  0   done
  2   usage error: a bad flag, a part that the platform does not have, a directory that cannot be
      used, or a file of --with that cannot be read or put in
  4   the roost or the start is refused, or the roost and --with lack what the file needs
  5   internal error

Usage:
  tyto roost device [flags]

Flags:
      --bundle string       the bundle of the tree; the tree's only one, by default
  -h, --help[=true|false]   help for device
      --machine string      the machine of the roost whose serial number of the part is written; without it none is
      --part string         the part, a component of the platform's hardware.yaml; required
      --platform string     the platform tree; required
      --roost string        the roost; the working directory by default (default ".")
      --with FILE           a YAML file of what the roost does not say
```

## `tyto roost gaps`

```text
List what a sanitized capture shows that the roost's family and platform trees do not say. Each capture is
read only once its sanitize report verifies, with the --denylist given and the capture's waivers, as tyto roost scaffold reads
one: --waivers, which names one capture's and so needs --capture, or else the roost's waivers/<capture>.jsonl where it
holds one. It is read only if its family is one the roost or tyto has; tyto capture tag --family records it on a
capture that lacks it. Nothing is written. A capture --capture names that cannot be read is refused. With every capture
of the roost, one refused for what is its own (a report that is missing or cannot be held to its rules, its family, or
a body or file the importer refuses) gets the line "<capture> refused - 1 <why>", in the words of its refusal, and the
rest are read. A leak is no gap: a capture whose verify finds a value, as a denylist entry it holds, refuses the run,
as one that carries the UNSANITIZED marker, or whose marker cannot be looked for, does, and as a roost whose sets
cannot be read does, all with the exit of a policy refusal.

A line holds the capture, the class of the gap, the file of the roost that would say it, how many answers or states show it,
and where in that file, or for a measure or an identity in the capture, it belongs. The classes:

  answer-form    an answer the capture shows, the form of a not-found or an unauthorised one, that the family states no form of
  header-order   the headers of the unauthorised answer, which the family states in another order
  etag-form      the ETags of the capture's answers, which the family states no form of
  error-form     the error bodies of its failures: the envelope, the code and the message id, which the family states none of
  quantity       a measure the capture shows that no stated row of the platform tree binds, listed at the set of the
                 controller that answered it, where a row binds it
  identity       a serial or part number, a UUID, a MAC address or a GUID the capture shows of a part of the hardware, as a
                 stated row says whose the resource is, that no stated row of the platform tree binds, listed as a measure is
  state          a named state the capture records that the set's entry for it does not tag
  level          the level of a relayed controller that the set's entry for it does not tag
  fingerprint    answers the family's fingerprint names no controller of, but for the known ones below
  image-key      an inventory member naming the BMC's image, under a family with no image key rule
  unkeyed        the BMC's image, at /key/image, or the level of a relayed controller that answered, at /key/relays/<id>,
                 that the family's key cannot read: tyto roost scaffold refuses the capture until it does
  page-size      a collection the capture shows in pages, of a type the family states no page size of
  defect         answers at a path that strict JSON refuses, which the set naming the capture does not declare: serve
                 refuses the capture until it does
  untagged       a capture that no set of any platform tree names
  unlinked       a set keyed by the image the capture shows that names a machine and no capture: tyto roost compare holds
                 what the set binds to the machine, not to the capture, so no measure of such a capture is listed
  refused        a capture that cannot be read, with why, in a run over every capture

At most 4096 gaps of a class are listed for a capture; a line "<capture> more - <n> -" counts the rest.

Answers the family's fingerprint names no controller of at the Redfish service's own documents are known, and no gap:
$metadata and odata under /redfish/v1, and JsonSchemas, Schemas and Registries there with all under them. A BMC's web
server may tag those as it tags files, which no mark names. A line "<capture> known - <n> /fingerprint/controllers"
counts them, as a "known" member of the capture does with --json; neither the exit nor --propose heeds them. One whose
ETag has the digits the marks give a relayed controller may be the relay's, and is a gap as any other; no other mark
keeps one open.

A roost that holds no captures prints the line "the roost holds no captures to compare", and --json an "empty" member with
it. That is no error, so the exit is 0, but it is no claim that anything is covered.

A value of a capture is never printed: a gap is a class, a place in the roost and a count. With --json the output is one
object of the captures and their gaps.

With --propose, gaps prints in place of the gaps the YAML that would close them, and writes nothing. Each fragment is a
document headed by comments: "# proposed:" names the capture, the class and the count; "# file:" the file it goes in; "#
at:" the JSON Pointer it is added at (a list's entries are appended to the list there), "# replaces:" one whose value it
replaces, or "# create" a new file. "# judgement:" says what is left to decide, "# needs capability:" names what the
roost cannot state yet, with no YAML where nothing can be, and "# then:" a command to run once it is in. A value the
family states from a capture or by hand, or a key a file states that is no value, is never proposed again. An error's
envelope, code and message id are read over every capture of the family, each as it verifies with its own waivers, and
proposed only where they all agree; the unauthorised and not-found answers and the form of the tags too, the default the
form most images show and each other image stated apart, but a relayed controller's only where they all agree; a capture
tells the form of the tags only by what it shows, bodies its tags can be tested by and letters in them. A page size is the
step of the pages' links to the next, over every capture of the family, from capture where a page shows as many members,
else from manual and yours to own; it is judged where a link gives no step or the steps differ. Such a value stated
provisional or emulated is proposed again, its from replaced where the captures show it, else whole; any other is not. An
image key is read off a member every capture of the family names its image by: an inventory member of a dotted version its
id does not hold, related to a manager or alone of the manager's version; else the BMC's one manager; else any other
such member, judged as one nothing shows is the BMC's. Its pattern is fitted to the names they give, and the key of each
set that lists a capture of the family goes with it, of the version it cuts. A capture left out of what is read over the
family is counted in a judgement.
Printed as the capture holds them: resource paths and the pointers of their members, with a broken body's query (a role's
path that may be a unit's own id is judged instead), a gauge's reading, a page size, a relayed controller's level, the
line, channel and version an image key cuts, collection type names, header names and the values of those of a form tyto
knows, the unauthorised answer's member names, and the state names and unit label the capture is tagged with.
Every other text is a form tyto knows, such as a registry's code or a type, or is left blank, and a number in an answer's
body is 0. A capture read as a baseline gets a new family of its own name. A
relayed controller whose level the family's key does not cut from the name its member gives is proposed a pattern fitted
to the names the family's captures give: the family's own with its version widened to any word, the dotted version in a
word, the whole name, or a word of the name with a digit, a dotted one first, where it cuts every name to a level that
is no unit's own, one for them all unless they differ in a dotted version, which each capture's level is then cut from:
the version alone where the names' words hold more beside it, as a build after a dash does, each word holds one dotted
version after the same text, and it tells them apart as the words do, so a later build of a version seen reads as that
version's level; where none does, or the names differ in a word that may be a unit's own, as a serial, or in one no
version explains, it is judged. An untagged capture is proposed into the set it fits, one of a controller its tree gives
the capture's family, keyed by the image the capture shows, or by none where the family reads none, in a tree whose
captures each show its system and chassis model, with the conditions it shows on that tree, its unit among them, and the
bodies it breaks declared, where the tree takes the entry, holds every relayed controller the capture shows, and
tyto roost check would model the capture listed; a set that lists a machine and no capture, and that gaps lists as unlinked, takes
it as its primary, ahead of the machine, where the capture is keyed by an image and each machine the set lists shows its
system and chassis model, and the set's unlinked judgement says why where it does not. A capture keyed by an image,
whose model one tree's captures and machines each show, at a level of its BMC that tree holds no set of, is proposed
into it as a further level set: the set, keyed by the image, listing the capture and binding its host's power and image,
the level added to the topology, and a new bundle at it, each relay at the level the capture shows, its components
judged for you to state, as a firmware's version is the capture's own text, where the tree holds a set of each, takes
the entry, and tyto roost check would model the capture on the bundle; the three go together or not at all, and it is never
proposed into a tree, or a set, of another model. A capture proposed into a set has its measures bound there at once, a
row sharing the signal a set of another level of the controller binds the place to, where one does by a row of that
place alone; and a measure at a place that another bundle selecting the set it would go in binds in a set of its own is
bound instead in the set that lists the capture, sharing that row's signal, or judged where that row is a pattern's, or
names a signal the tree does not hold, or where no set of the tree lists the capture, or a set of that bundle does, as a
second row there would bind the place twice. Each capture of a run reads the roost as what the run proposed before it
would leave it, and of two whose proposals exclude each other, the first holds. Otherwise, as where several fit, no set
fits, or a capture of the same conditions is listed, it is judged; a capture of another unit is tagged with it by tyto
capture tag --unit. Every gap is proposed for or judged, the measures of a capture no set names, and no proposal lists,
at once; a measure a row of a pattern binds is no gap. Nothing is proposed that would take a file past the bytes or
nodes its loader reads it within, its tree past a tree's, or the roost's trees past the bytes a check reads, with the
file written at two spaces to a level, as tyto writes its files, and what the run's other captures propose counted: what
would is counted in one judged fragment of the file and class, and a signal is proposed only with its row, and not past
the entries or key work a tree's loader reads. Nor is a measure's row proposed where a check would refuse it: past the
stated rows a bundle that selects the set may hold, or at a place that a capture the set's bundles start, or may start,
does not show, but where that capture shows the relay dark and holds none of its set's paths; each is counted in one
judged fragment of the set and class. With --propose the exit is 1 where anything is proposed or judged, and 0 where
there is no gap.

With --series, gaps reads a series in place of the roost's captures: captures of one BMC, taken while somebody made one
trouble after another in its machine, that its series.yaml lists with what was done before each. They need not be in the
roost, and may be partial, but each has to be complete and sanitized, with its log entries kept and with one key for
them all, and its report has to verify as another's does. It prints what the BMC does at rest, and for each trouble what
came of it in every round: the sensors that followed, the log entries, and the changes of a health, a state, a power
state, a link or a resource. What the BMC also does at rest is left out, as is what tells of a sensor that showed itself
irregular, in some rounds only, in any of the troubles; what did not come at the same steps of every round is counted
alone. The line "<trouble> <verdict>, rounds <n>" says "said" where something came, "silent" where a sensor followed and
nothing was said, "unreached" where no sign shows that the BMC got it, and "void" where the series does not tell, with
why in lines of their own. So is a trouble for which a log was first read too late to tell its old entries from new, or gave
an entry's id to another. What is wrong with the captures at rest is told in the lines "rest why".

What a series shows is held to what one controller set, and the hardware file of its tree, state: to --set, or to the only
set whose hardware has every signal and part that the troubles name. The line "held to" names it; where there is none, that
is said on standard error, and the exit is 0. For each trouble, tyto roost works out from the values that were set which limits
are passed, what the logs then say, and what the rows that show a health show, and prints a line for each answer, with the
step and the place, "-" for what is of no step:

  alike      the BMC and the roost say the same
  otherwise  both say something there, and not the same
  unheard    the roost states it, and the BMC did not say it
  unstated   the BMC said it, and the roost does not state it
  unheld     it cannot be held to the roost, with why where that is not the place
  nothing    nothing came of the trouble, and the roost states nothing of it

"otherwise", "unheard" and "unstated" are differences, for which the exit is 1. With --against it is held to another series
in place of the roost, trouble by trouble, by the same lines: the series of a simulated BMC that the same steps drove, for
one. Neither the times nor what either does at rest is compared, and a trouble that one of the two lacks is told and is no
difference.

With --series and --propose, gaps prints the YAML that would have the roost state what the series shows, in the form that
--propose gives any other: limits with their number and hysteresis, the rules of a part's health, the rows that show them,
and the log's entries, with the reading and the limit in their texts as placeholders. A judgement gives the readings between
which a limit was passed and was over; of the hysteresis they allow, the least is given. The words of DMTF's that stand in
for a firmware's are taken out where the series tells what the firmware says there, or that it says nothing. The fragments
of a trouble go together, and each trouble reads the roost as those before it would leave it. Nothing is proposed for a
trouble that is void, or that did not reach the BMC.

The BMC's own IPMI log and its event stream are in no capture and are not looked at. The lines hold no text of an entry,
but do hold the paths and names of what followed or changed, and a state as Redfish words it, or "other" for one in
words of its own. With --json and --propose the texts are there, numbers named where they can be: that output is as private
as the captures.

Exit codes:
  0   the roost says all the capture shows, but for known answers
  1   gaps were listed, or a capture that cannot be read was, among every capture; or a series
      differs from what it is held to
  2   usage error: a bad flag, or a directory, capture, denylist or waivers file that is not
      there or cannot be used
  4   a capture or the roost is refused
  5   internal error: the capture could not be verified, or standard output could not be written

Usage:
  tyto roost gaps [flags]

Flags:
      --against string         a directory with another series of the same troubles, as of a simulated BMC: hold --series to it in place of the roost; not with --set or --propose
      --capture string         a sanitized capture of the roost, by its name in captures/sanitized or its directory there; every capture of the roost by default
      --denylist string        a file of words the residual scan reports, one per line, as capture verify takes it
  -h, --help[=true|false]      help for gaps
      --json[=true|false]      print the gaps as one JSON object
      --propose[=true|false]   print the YAML that would close each gap, in place of the gaps; not with --json
      --roost string           the roost; the working directory by default (default ".")
      --series string          a directory with a series.yaml and the captures that it lists: print what followed from each trouble of them, held to what the roost states, in place of the gaps; not with --capture
      --set string             the controller set that --series is held to, by its file in the roost, platforms/<tree>/controllers/<controller>/<level>.yaml; the only one whose hardware has its signals by default
      --waivers string         a file of waivers for residual findings, as capture verify takes it
```

## `tyto roost gpus`

```text
Print the file by which owlet shows a guest the GPUs of the machine through NVML: its kind GPUs. The GPUs are
the parts of the kind gpu in the platform's hardware.yaml, 1 to 8, in the order of their PCI addresses, as in NVML; those that the
PCI layout does not have come last, by their names.

  from the roost   the GPUs; the keys of the state port for their UUID, serial number, part number, fabric GUID, power state and
                   health, each where the port of this platform tells it of one of them; those of the temperature, the power and
                   the module, by the kind of a signal of the GPUs, and of the slot and the tray, by that of a signal of the
                   GPUs, of a part that carries them all or of the chassis, each where one signal alone fits; the faults of a
                   lost GPU; and as the NVLinks of a GPU the parts with a link that name it as their board, by the numbers at
                   the end of their names
  from --with      the member mokka, which says what NVML has of the product, as its memory and its driver: required, with its
                   version and system.driver_version. And the keys that the roost does not settle: that of the serial number of
                   the chassis, and of each fact above that no signal has the kind of, or several

--with names a YAML file with members as the file is to have them. They are put in as they are written. One that comes from
the roost is refused there, and so is a key that the state port of this platform cannot tell. A comment at the top lists the
signals that fit a key which is not in the file, and those of the GPUs that have no kind and that no key names. The far end of a
link is not in the file, as no roost has it.

The platform is started as tyto serve starts it, without a listener, and refused as serve refuses it.

Exit codes:
  0   done
  2   usage error: a bad flag, a part that the platform does not have, a directory that cannot be
      used, or a file of --with that cannot be read or put in
  4   the roost or the start is refused, or the roost and --with lack what the file needs
  5   internal error

Usage:
  tyto roost gpus [flags]

Flags:
      --bundle string       the bundle of the tree; the tree's only one, by default
  -h, --help[=true|false]   help for gpus
      --platform string     the platform tree; required
      --roost string        the roost; the working directory by default (default ".")
      --with FILE           a YAML file of what the roost does not say, at least mokka; required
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

## `tyto roost layout`

```text
Print where things are at PLACE of the roost, with every range of names written out:

  platforms/NAME  the parts of a machine as boxes, and what its air and its coolant pass in which order, from the
                  layout.yaml of the platform
  racks/NAME      what stands in which units of a rack, on which manifold, and whether there is a cooled door behind it
  halls/NAME      where the racks of a hall stand, which contained aisle each has in front of it and behind it, and
                  the pods of rows or racks that the hall names

All lengths are millimetres: across to the right, up, and away from who looks at the front, from the lower left front corner.
A hall is seen from its south side.

With --json a program gets the same as one JSON object. A hall names its racks and a rack its platforms: each has a call of
its own. The file is held to all that roost check holds it to.

Exit codes:
  0   done
  2   usage error: a bad flag or argument, or a directory that is not there or cannot be used
  4   the roost is refused
  5   internal error

Usage:
  tyto roost layout PLACE [flags]

Flags:
  -h, --help[=true|false]   help for layout
      --json[=true|false]   print one JSON object
      --roost string        the roost; the working directory by default (default ".")
```

## `tyto roost pci`

```text
Write the PCI layout of a computer of a platform tree from listings of its functions, as its operating system
gives them: platforms/<platform>/pci/<computer>/<name>.yaml.

Each LISTING is a file in one of three forms, known by its first line:

  functions  a line for each function, as "0000:01:00.0 vendor=0x1234 device=0xabcd class=0x060400 numa_node=0", a key for
             each file that sysfs has of it and the value as it is there. Read besides are subsystem_vendor and
             subsystem_device, revision, secondary_bus_number, current_link_speed and current_link_width, max_link_speed
             and max_link_width, and root, as root=pci0000:00, the root's directory. All but the first three may be left
             out or, root aside, be empty; numa is another name of numa_node, and any other key is passed over
  paths      the path of each function below /sys/devices, one to a line, or all that find /sys/devices prints
  lspci      the output of lspci -nn -vv, or with more v

All are of one computer, and are read together: each gives the facts it has, and two that disagree are refused. At least
one gives the ids and class of every function. A function's parent is written only where a listing proves it: a path, or the
bus that a bridge is said to have on its far side. What lspci read as all ones, of a function that had dropped off the bus,
is not known: another listing has to give its class. What no listing says is named in the function's unsaid. No serial number,
network address or other mark of one unit is read or written, but --from is written as given: name no site and no host.

The layout is for the firmware that --firmware names, or, without it, for every bundle, and is then the computer's only one.
A layout that roost check would refuse is not written, and one that is there is replaced only with --replace.

With --against nothing is written: the listings are compared with the layout of that name. They are of the computer itself at
another time, where everything counts, or with --guest of a guest that is shown the layout. What counts is where a function is,
not its address, as buses are numbered anew when another card is in, or in a guest. Root buses are matched first: each with
the one of its own number where the two agree in some function, and the others in their order, or all in their order where
more functions agree so. Of roots in their order as many functions as can be agree, and the first of several that are alike
are taken. On a root that matches none, every function of the layout is missing and every one listed is extra. Below two that
match, a function is the one that the same device and function numbers lead to, and, for virtual functions past the bus of
their card, that is as many buses past it. The listings have to say where each bridge is, but for one with the address and the
id of a bridge in the layout.

The file is named, then how many functions the layout has and how many of them were found, and "same" or the number of
differences in each class. Then each difference has a line, at most 20 of a class:

  missing    a function of the layout that is not there
  extra      one that is there and not in the layout
  moved      one that is missing at its place where one of its id is extra at another; not a bridge
  root       a root bus that has another number
  id, class, subsystem, revision, link, maxLink
             a number of a function that is found, moved or not

The last two have the layout's first, then what is there.

With --guest two things are told and are no difference. The guest's own devices have a line each that starts with "own", at most
20: what is on bus 0000:00 or below it and is not in the layout, or is there in place of a function of the layout, which is
missing then; and an empty port on another root bus that stands for a function 0. And one line counts, by their class, what
a guest shows otherwise whatever the layout has: the numbers of its root buses; the id, the subsystem, the revision and the
link of its bridges, which are its hypervisor's, though not their maxLink; and the link of a function that is down on either
side, as a guest has none that is, and shows none on bus 0000:00.
What a guest cannot be shown is missing, as what is lost is.

The last line counts what was not compared: a fact that one side alone says, and the place where a side does not say it, for
which a function is found by its address or its id. The NUMA node is never compared.

Exit codes:
  0   done
  2   usage error: a bad flag or argument, or a directory or listing that is not there or
      cannot be used
  4   a listing, the layout or the roost is refused, or the layout is there already
  5   internal error
  10  with --against, the listings differ from the layout

Usage:
  tyto roost pci LISTING... [flags]

Flags:
      --against string         the name of a layout to compare the listings with, in place of writing one; with no flag but --roost, --platform, --computer and --guest
      --computer string        the computer of its hardware that was listed; required
      --firmware string        the firmware the listings were taken at, as <kind>[/<class>].<firmware>=<version>, with commas between
      --from string            where the listings were taken, in words that the file keeps; required, but with --against
      --guest[=true|false]     the listings to compare are of a guest that is shown the layout
  -h, --help[=true|false]      help for pci
      --name string            the name of the layout, as that of the firmware level; required, but with --against
      --parts string           the components that functions are of, as <address>=<component>, with commas between
      --platform string        the platform tree to write into, or that has the layout; required
      --replace[=true|false]   write in place of a layout of that name
      --roost string           the roost; the working directory by default (default ".")
```

## `tyto roost scaffold`

```text
Write the repetitive files of a roost from one sanitized capture of it, so that a characteriser starts
from a platform tree that checks and states what is left.

The capture is read only once its sanitize report is beside it and verifies as tyto capture verify verifies it, with the
--denylist given and with --waivers, or else the roost's waivers/<capture>.jsonl where it holds one, and never if it
carries the UNSANITIZED marker. Its family must be one the roost or tyto has; tyto capture tag --family records it on
a capture that lacks it. What is written, as new files under platforms/<platform>/ alone:

  topology.yaml                   the BMC, and each controller the capture shows, relayed behind it, with a join to each:
                                  one that answered, and one dark in it, of which it shows a trace and no answer, at a
                                  stand-in level; a controller the profile of the capture's image relays that the capture
                                  shows no trace of is not written; a join waits for the host's boot where the capture
                                  shows the host on and past its POST, and answers always where it does not
  hardware.yaml                   the computer, a signal for each gauge and discrete reading the capture shows that holds
                                  it, an exponent form's as its plain decimal or, past what one holds, as captured, with
                                  its kind where the capture proves one, the wiring and statechart the model needs, and the
                                  state its boot completes at where the capture shows the host on and past its POST; a
                                  counter is left to gaps --propose, which judges the rate one capture cannot show
  bundles/b1.yaml                 the one bundle, each controller at its level
  controllers/<id>/<level>.yaml   a set for each controller: the BMC's names the capture, with its image key where the family
                                  reads one and the level of each relayed controller that answered, as the family's key reads
                                  it, and every set binds the places the capture shows its host's power and the readings
                                  its controller answered at, the BMC's its image too
  divergences.yaml                the stand-ins, listed in a node's status as provisional: the signals, a join that answers
                                  always for want of a boot to wait on, and the level of each dark controller
  states.yaml                     the states the capture records, when it records any

With --machine, machines/<machine>.yaml too: one style for each controller that answered, drawn from the head of its
first answer, and each answered resource as plain data under its style. Its set lists the capture first, which compare
holds the tree to, and the machine beside it, which scenarios start. A collection that came in pages is written whole,
with no link to a next page, since the family says how it is paged. One the capture does not hold all of, for a page it
lacks, is written with the members it has, and is said on standard error, as is one whose count is higher than what its
pages give. A resource whose path no machine may hold is left out, and is said there too. The file holds what the
capture shows and no more: the answers to what is missing, and the failures, are for the characteriser. A capture too
large for a machine file, or one the roost's machines have no room left for, is refused.

Each relayed controller written is said on standard error, "relay <id> at <level>:", and whether its level is the one
its answer gives, as the family's key reads it, or a stand-in level, as it answered nothing. A system whose power the
tree does not bind, for a path that no row can name or a state other than On and Off, is said there too. A body of the
capture that strict JSON refuses is declared a defect in the capture's entry, by its path and the way it breaks, and
each that no set of the roost declared already is said on standard error as "declared a body strict JSON refuses:
<path> <fault>". A broken body the tree is built from, a system, chassis or manager of any controller, refuses the
capture. A capture is refused where the family's key does not read its BMC's image, or the level of a relayed
controller that answered, and where it relays a controller the profile of its image does not. A value the capture
cannot give is left unstated, and a node served on the files lists it as a stand-in. A platform tree that is there
already is never written into: if it, or any file to write, is there, nothing is written.
A run that fails part way, or that SIGINT, SIGTERM or SIGHUP ends, removes what it wrote, and says so where it could not.
Where standard output cannot be written, what was written stays, and each file is named on standard error as
"wrote <file>".
tyto roost check exits 0 on what is written.

Exit codes:
  0   done
  2   usage error: a bad flag, a directory, capture, denylist or waivers file that is not there
      or cannot be used, or a file that cannot be written
  4   the capture or the roost is refused, or a file to write is there already
  5   internal error: the capture could not be verified, or standard output could not be written
  13  a signal ended the run; nothing was written, unless it says what it wrote could not all be removed

Usage:
  tyto roost scaffold [flags]

Flags:
      --capture string      a sanitized capture of the roost: its name in captures/sanitized, or its directory there; required
      --denylist string     a file of words the residual scan reports, one per line, as capture verify takes it
  -h, --help[=true|false]   help for scaffold
      --machine string      the name of a machine to write too, from the capture's answers, which must not be there; the tree's set then lists it beside the capture
      --platform string     the name of the platform tree to write, which must not be there; required
      --roost string        the roost; the working directory by default (default ".")
      --waivers string      a file of waivers for residual findings, as capture verify takes it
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
and listing in status each write no model stands behind. The operator API gains the machine's physical acts, under
POST /admin/v1/machine/ (GET /admin/v1/openapi.json lists every route the node answers), how a
computer's OS answers a graceful request (POST /admin/v1/machine/os {"computer", "response": honours, ignores or
delays, and "delay" with delays}), the controllers' reset, factory-default, lockdown and unlock
(POST /admin/v1/controller/...), and GET /admin/v1/snapshot
and POST /admin/v1/restore of the machine and each controller's durable state, which drops every pin.
POST /admin/v1/snapshot/take {"name"}, which can be scheduled for an instant, keeps a snapshot until the next, and
GET /admin/v1/snapshot/taken?name= answers with it.
A reset of a controller, by the operator or by the BMC's own Manager.Reset, takes it down for its boot: the BMC then drops every
connection unanswered, sessions ended unless its set has reset-keeps-sessions, and the relayed controller answers
through the BMC's not-ready form. The controllers' power is the machine's: while its AC is lost every controller is
dark, the BMC dropping every connection unanswered, writes included, and their sessions end with it; when the AC comes
back each boots as after its reset. An AC cycle is a loss and a return at once: the controllers lose their sessions
and boot. A restore of a snapshot taken without AC leaves them dark, and one taken with it finds them up. A panic in
the relayed controller takes it alone down, listed among the failures, until the operator resets it. A model is not
served with --replay-writes=pin.

--scenario names a scenario of the --roost and serves a node at its start: the machine it applies to (--machine names it,
and may be left out when there is one), on the bundle the scenario gives it, with the machine's own capture. The
scenario's steps are not run, but its schedule is: each node is loaded with its entries before it is announced, those due
at once are made, and the rest fall due on the node clock. A node that refuses an entry ends the start with exit 4. It
excludes --replay, --platform, --bundle and --family.

--vm names a YAML file that has a modelled node run the host of the computer its BMC powers as a virtual machine, a
process of QEMU that the node starts at the computer's power-on and ends at its power-off, so that the guest answers
the OS's part: a press of the power button, a graceful shutdown or restart, an NMI. Its keys are qemu (the program: a
path, or a name looked up on the path of programs; required), architecture (the host's, x86-64 by default, or
aarch64), code and vars (the firmware's code and its variables' template, both or neither, beside the program by
default), memory (MiB, 2048 by default), processors (2 by default), disk (MiB of each disk file made, 1024 by
default), accelerator (kvm, which must then be usable, or tcg, software emulation; by default the system's own where
it can be had, else tcg), directory (required), network or cards, unlisted-cards, slots, virtio-console, virtio-ports,
orders, state-port and pci-layout. An unknown key is refused. A relative path in it is the file's own directory's.
Node i uses directory/node-i, locked while it runs, and the program is run once to prove the settings before the node
listens; a program, firmware or directory that cannot be used ends the start with exit 2, naming which. A client's
virtual media insert makes the node fetch the address it gave (bounds in the serve guide). The guest's identity
(manufacturer, model, serial numbers, UUID) is the capture's as the node serves it. The guest has one disk for each
drive of the computer's storage that Redfish shows, at most 64 (where it lists none, one for the disk that install in
the platform's hardware file names): the node makes them in its directory as disk0.raw, disk1.raw and so on, sparse,
the first time, and keeps one that is there as it is. The guest has one network card for each EthernetInterface of the
computer's system that Redfish shows with a unicast address of its own, at most 8, each with that address (one card
with a default address, made apart for each node, where there is none). A card leads nowhere unless the mapping
network says where the first does: tap (the name of a tap that you made without a script; %n stands for the node's
number) or else the user network, unrestricted, with tftp (a directory to serve), bootfile (the name in it that a
network boot fetches) and http (an http or https address that an HTTP boot fetches from); network: {} is the user
network alone. There the guest finds nothing at a cloud's metadata address, 169.254.169.254, unless metadata is open
or names a service of yours (unix: and a socket's path, or a host and port), or setup a directory of seeds for
cloud-init. The mapping cards takes its place and says it of each card, by the Id of its EthernetInterface: tap, tftp,
bootfile, http, metadata and setup as above, outside: true for the user network alone, socket and peer for a cable
(the unix datagram socket of this end and that of the other), speed, in Mb/s, that the guest reads of the card, and
model, virtio by default or e1000e, an Intel card on PCI itself, of 1000 Mb/s alone; a card that it leaves out leads
nowhere. The list unlisted-cards gives the guest cards that Redfish shows nothing of, each a mapping with mac, socket
and peer. The mapping slots says what is in the guest's PCIe slots, by number, 1 to 8: vfio-user, the unix socket on
which another program serves a PCI device, and functions, for one with virtual functions: their count and vfio-user,
the socket of each, %f in it its number, at most 128 functions over all slots; and part, for a device that follows a
part of the machine, by its name in the platform's hardware.yaml; slots with one part go and come together. The node
connects at each start of the virtual machine, and the host does not start where nobody listens. A device with a part
is there only while the part works: at a start without it nobody need listen, and the node connects anew when it comes
back, or at the next start for a device with virtual functions. Beside part, control is the unix socket on which that
program is told the serial number, the part number and the addresses of the part before each connection, given in one
slot of the part; where it does not take them the slot stays empty, and the host starts without it. Slots are for
Linux alone. virtio-console is the unix socket at which another program listens for a console of the guest beside the
serial ports. virtio-ports is a list of ports of the guest, each a mapping with name, as which the guest finds it, and
socket, the unix socket at which another program listens. orders is the unix socket at which another program has
orders for the computer: to hold it with no system, to start it once from a kernel that the program gives, or to reset
it; no other's reset ends its hold. With state-port: true the guest has a virtio-serial port, tyto.state, on which it
reads the state of its machine as lines of JSON. With pci-layout: true it is shown the PCI layout that the platform
tree has for the computer at the bundle: buses, ports and switches, and for an endpoint a stand-in that is there and
does not work; status's divergences count what cannot be shown. The snapshot and restore of the operator API answer
409 while the computer is on or changing its power. A host that vanishes unbidden turns the computer off and is listed
in status's failures. The flag needs a modelled node whose computer has a host.

--host-program names a program that a modelled node runs as the software of that host instead, in place of an operating
system and its services. The machine walks the POST, and the program is started at boot complete with no
arguments; TYTO_NODE, TYTO_COMPUTER, TYTO_SERIAL and TYTO_UUID in its environment say which host it is, and no other
variable that begins with TYTO_ reaches it. Its standard streams are the host's serial console. A press of the power
button and a graceful shutdown or restart are a SIGTERM to it; its end after one, or by itself with status 0, turns the
computer off. Any other end by itself is a crash: the computer stays on with nothing running, and status's failures list
it. A reset, a forced off or a power loss kills it, with what it started, and so does the end of tyto. Left running are
a process of another user, as sudo starts one, a container that a daemon runs for it and, on any system but Linux, a
process that left its process group. It runs as you do, in no sandbox. The snapshot and restore of the operator API
answer 409 while the computer is on or changing its power. A program that is not found or may not be run ends the start
with exit 2.

The operator API's token is read from TYTO_ADMIN_TOKEN or from the file --admin-token-file names, never both, and has at
least 16 characters, printable ASCII with no space among them. A file that is not there is made, mode 0600, with a new
token. Where neither is given and --admin-addr is a loopback address (127.0.0.1 or ::1) or unix:<path>, a token is drawn
for the run and printed once on standard output, as "token <value>" after the addresses; on any other address it must be
given. The file is read again at each request, so a new token takes the place of the old while the node runs; where the
file is gone or no good by then, the last good token stays in use, and standard error says so once for each reason.

Other tokens may only read: one from TYTO_ADMIN_READ_TOKEN, or up to 64 from the file --admin-read-token-file names, one
per line, where an empty line and one that begins with # are passed over. Each is as the one above, and none is the
admin's or there twice. That file is read again at each request too: a token whose line is gone has ended, and the
others go on. Such a token is enough for the reads but for snapshot, snapshot/taken and schedule, and for graphql; any
other call answers it with 403, read-only. It is told no seed, and no value of a setting, an image's address or a pin.

Keep the operator listener off any network the tool under test can reach: loopback (the default) or unix:<path>, the
whole path of a socket that its owner alone can open. A name, as localhost:9443, is no address. status reports exposure
otherwise, TLS or not. A clock advance steps at most 24 hours.

A signal that ends the run gives the calls of the operator API that still run 2 seconds to answer. The run then waits until each
of them has ended.

The operator listener speaks plain HTTP, or, given --admin-cert and --admin-key, TLS with that one certificate on every
node of the run. It asks for no client certificate, and a unix socket takes neither file. Both files are read again
at each connection, as the token's is at each request, and a pair that is gone or no good by then leaves the last good
one in use.

A file of credentials that its group or others can read or write is refused with exit 4: that of --accounts, of
--admin-token-file, of --admin-read-token-file and of --admin-key, and that of --vm where it holds hmc-password. The
group of a file that root owns may read it, as Kubernetes mounts a secret. --insecure-files takes them all.

Where the platform serves IPMI over LAN, at any of its bundles, the node answers it over UDP on --ipmi-addr and
prints that address after the other two. Elsewhere the flag does nothing.

With --count N it serves N nodes in the one process, node i on the ports --addr, --admin-addr and --ipmi-addr name
plus i-1 (a port of 0 binds any free one), or on unix:<path>.i; it prints each node's addresses in turn. Each
node serves its own identity, drawn from the capture's under --deployment-id and its number, so the same
deployment id and number always serve the same identity. A panic in one node restarts that node alone, as after
a reset of its controllers (on a replay, an AC restore), and is listed in its own run validity. --inventory writes
one record per node, mode 0600: its number, its addresses, that of the operator API as --admin-addr takes it and
whether TLS is on there, the first Administrator to log in as, the serials, UUIDs and MACs it serves, and what it
shows at each place its platform declares. Every node draws its own IPv4 addresses from the
same 508 reserved ones, so the last node's number times the capture's addresses may not pass 508.

--node-number N serves node N of the deployment first, for nodes that are started one by one: it has the identity that
node N of one run of them all has. Its addresses are the ones given, whatever its number.

--identity names a YAML file of numbers that a modelled node starts with, any of their kind, real ones too. Under
nodes, by the node's number and then the part's name in the platform's hardware.yaml, it gives serial, part-number, uuid, guid,
mac.<port> and guid.<port>, as machine-replace takes them. In place of a part, the path of a Redfish resource gives the mac,
serial, part-number and uuid that it shows, as machine-identity takes them: the BMC's own address, or the system's serial
number. The board of a controller that --emulate runs must have a place for a number that is that controller's own. The other
addresses of a part follow one that is given, as in a new part. All else is as without the file: the node's own under
--deployment-id or --count, and the capture's otherwise. A number that no row of the platform gives the part or that the
resource does not show, two texts for one number, a text that is no number of its kind, the MAC address of a group, a part or
a node that is not there, one address given twice or that another part keeps, and a serial number that IPMI cannot show end
the start with exit 2, naming the place and never the number. With --node-number and no --count the file may name the nodes
from 1 to 64 that others serve: the log says how many.

--place slot=12 has every node show 12 at the place slot, where the platform's placement.yaml says a tool reads it. A
place not given shows as captured. A name the platform does not declare, or a value outside the place's range, is
refused.

Exit codes:
  0   stopped by a signal, or by the end of standard input
  2   usage error: a bad flag, setting or address
  4   the input is refused, or a file of credentials is open to its group or others
  5   internal error

Usage:
  tyto serve [flags]

Flags:
      --accounts string                file of the accounts that may log in, one user:password:role per line; over the settings file; with none, one Administrator is generated, unless the bmc is emulated, whose firmware has its own
      --addr string                    the Redfish listener's host:port (default ":8443")
      --admin-addr string              the operator listener's address:port, which has no name, or unix: and the whole path of a socket (default "127.0.0.1:9443")
      --admin-cert string              file of the certificate the operator listener shows, in PEM with its chain, which has it speak TLS; read again at each connection, so that it may be replaced while the node runs; needs --admin-key; not at a unix socket
      --admin-key string               file of the key of --admin-cert, in PEM, read again with it
      --admin-read-token-file string   file of up to 64 tokens of the operator API that may only read, one per line, in place of TYTO_ADMIN_READ_TOKEN, read again at each request, so that one may be added or ended while the node runs
      --admin-token-file string        file of the operator API's token, in place of TYTO_ADMIN_TOKEN, made with a new token if it is not there, and read again at each request, so that it may be replaced while the node runs
      --alarms string                  on, or off to start every alarm of a modelled node's machine turned off, which tells nothing until the operator API turns it on (default "on")
      --bundle string                  the bundle of the --platform tree the node runs; the tree's only one, by default
      --config string                  YAML file of flag values
      --count count                    the number of nodes to serve, from 1 to 64 (default 1)
      --deployment-id string           the deployment the nodes' identities are drawn for; with --count above 1, or set, each node serves its own
      --emulate string                 the controllers to run from their own firmware images in an emulator, as the platform tree's emulation file for each says: bmc, hmc, or both as bmc,hmc. The node still listens on --addr and --ipmi-addr and hands what comes, unread, to an emulated bmc's own services, so that only faults of a connection or a datagram apply, and the operator's calls on the simulated controller are refused. An emulated hmc answers what the bmc relays to it. Needs --image and --vm, whose file gives emulator (the program that runs the image, required) and directory (required); only with a modelled node. The emulator runs in its seccomp sandbox, which Linux alone has: elsewhere give --no-sandbox
      --end-with-stdin[=true|false]    end the run, as SIGTERM does, once standard input ends, which it reads and drops: a program that holds the other end of a pipe has the node end with it, however it ends itself
      --family string                  the capture's controller family; the one the capture records, by default; only with --replay
      --graphql[=true|false]           have the operator API of a modelled node answer questions in GraphQL, each of which takes some memory while it is answered (default true)
  -h, --help[=true|false]              help for serve
      --host-program string            a program that the node runs as the software of the host of the computer its BMC powers, from the end of each boot until that host shuts down, is reset or loses its power: a path, or a name looked up on the path of programs. It is given no arguments; TYTO_NODE, TYTO_COMPUTER, TYTO_SERIAL and TYTO_UUID in its environment say which host it is, and its standard streams are the host's serial console. It runs as you do, in no sandbox. What it started ends with it, but for a process of another user, as sudo starts one, what a daemon runs for it, as a container, and, on any system but Linux, what left its process group. Only with a modelled node whose BMC powers a computer that has a host; excludes a --vm file that gives qemu
      --identity string                YAML file of numbers that the nodes start with, real ones too: under nodes, by the node's number and the part, serial, part-number, uuid, guid, mac.<port> and guid.<port>, as machine-replace takes them, or by the path of a Redfish resource, mac, serial, part-number and uuid, as machine-identity takes them; what is left out follows from an address given or is as without the file; only with a modelled node
      --image controller=FILE          the firmware image of each controller --emulate runs, as bmc=FILE or bmc=FILE,hmc=FILE; one that the emulation file does not list runs too, with a warning
      --insecure-files[=true|false]    take the files of --accounts, --admin-token-file, --admin-read-token-file, --admin-key and, where it holds hmc-password, --vm even where their group or others can read or write them
      --inventory string               the file to write each node's record to
      --ipmi-addr string               the IPMI over LAN listener's host:port, over UDP; only where the platform serves it, or the BMC is emulated (default ":8623")
      --machine string                 the machine the scenario starts; the only one it applies to, by default; only with --scenario
      --no-sandbox[=true|false]        run the --vm program and the --emulate emulator outside their sandbox, which leaves the firmware's system calls unfiltered: for macOS, the BSDs and a program built without seccomp; only with --vm or --emulate
      --node-number number             the number in the deployment of the first node served, whose identity it takes, so that nodes started one by one differ; with --count, up to 64; needs --deployment-id (default 1)
      --place name=value               the value every node shows at a place that the platform's placement names, as slot=12 or slot=12,index=11; one not given shows as captured
      --platform string                the platform tree of --roost to model the capture on
      --replay string                  the capture directory to serve, or to model with --platform; with --platform alone, the tree's own capture is served
      --replay-writes string           what a write does: refuse, as the family refuses it, or pin, stored as an operator pin (default "refuse")
      --roost string                   the roost whose families load beside tyto's own
      --roost-revision string          an opaque label of the roost's revision, shown beside its digest; at most 128 bytes of printable ASCII, with no space; none when empty
      --scenario string                the scenario of --roost to serve at its start: the machine's tree at the bundle it names, with the machine's own capture; excludes --replay, --platform, --bundle and --family
      --seed string                    the node's seed, in hex, from which every draw is made, so that a run repeats: session ids and tokens, IPMI sessions, the draws of protocol faults and of desync. Two runs of one seed repeat each other, so a login recorded in one works in the other; drawn afresh for each node where not given; status reports it
      --test-ca[=true|false]           attest with a test CA whose root is drawn from --deployment-id: the certificates and signed measurements of the parts a platform measures are re-signed under it; the operator API gives its root
      --vm string                      YAML file that has the node run the host of the computer its BMC powers as a virtual machine: qemu (the program, required unless --emulate is given: then the host runs as a virtual machine only where it is), architecture (the host's, x86-64 by default, or aarch64), code and vars (the firmware's code and variables template, both or neither; beside the program by default), memory (MiB, 2048 by default), processors (2 by default), disk (MiB of each disk made, 1024 by default), accelerator (kvm, without which the start is refused, or tcg, software emulation; if left out, the system's own where it can be had, else tcg), directory (the node's files, required) and network (where the first network card leads: tap, or the unrestricted user network with tftp, bootfile and http; nowhere if left out) or in its place cards (where each card leads, by its Id: these, a pair of unix sockets, or nowhere, the speed it shows, and its model, virtio or e1000e), unlisted-cards (cards that Redfish shows nothing of, each with mac, socket and peer), slots (by number, 1 to 8, vfio-user: the socket on which another program serves the PCI device in that slot of the guest, functions: the count of its virtual functions and the vfio-user of each, %f in it its number, and part: the part of the machine that the device comes and goes with, or none), virtio-console (the socket at which another program listens for a console of the guest beside the serial ports), virtio-ports (serial ports of the guest, each with name and the socket at which another program listens), orders (the socket at which another program has orders for the computer), state-port (true for a port on which the guest reads the state of its machine), pci-layout (true to show the guest the PCI layout that the platform tree has of the computer), and hmc-user and hmc-password (the account the bmc logs in to an hmc --emulate runs with, by Basic authentication on each request it relays, never with the client's own login; without them the hmc is asked with no login, and answers only what its firmware serves without one); only with a modelled node whose BMC powers a computer that has a host. The program runs in its seccomp sandbox, which denies it spawning, raising its privileges, setting its resources and what is obsolete: Linux alone has it
```

## `tyto version`

```text
Print the version of this build, then the format it reads, as --version does.

Usage:
  tyto version [flags]

Flags:
  -h, --help[=true|false]   help for version
```
