<!-- Generated from the code by go test ./internal/command -run '^TestReferences$' -update. Do not edit. -->

# Settings

Each setting of a command, and where it may be given. A value is taken from the command line first,
then the environment, then the `--config` file, then the default. The file is one YAML mapping of setting names
to values, at most 1 MiB, and an unknown or repeated key is refused. A credential is read from the
environment alone, or from a file that a setting names.
A fixed setting is no setting: its default always stands. A `TYTO_` variable whose name no command
reads is refused, naming it, except those that begin `TYTO_TEST_`, which belong to the tests. The program
roost reads `ROOST_` variables: where one is set, and nothing gives tyto the same setting, tyto says so on
standard error and goes on without it.

## `tyto capture`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `target` | flag, file |  | https://host[:port] of the BMC; required |
| `label` | flag, file |  | the label of the run, one path element; required |
| `controller` | flag, file | `bmc` | the controller's role |
| `note` | flag, file |  | an operator note |
| `state` | flag, file |  | the named states the capture shows, comma-separated: at most 8 ids of lower-case words joined by hyphens |
| `unit` | flag, file |  | the opaque label of the unit the capture is of: lower-case, at most 32 characters |
| `out` | flag, file |  | the output directory: the sanitized capture, or with --raw the raw one; default: in the roost |
| `auth` | flag, file | `session` | session or basic |
| `tls-fingerprint` | flag, file |  | SHA-256 of the expected leaf certificate, in hex, colons allowed |
| `ca` | file |  | a PEM file of the CAs that verify the target when nothing pins its certificate; default: the system's |
| `interval` | file | `250ms` | least time between request starts |
| `timeout` | file | `60s` | time allowed to each request |
| `max-body` | file | `64MiB` | largest body kept, in bytes, KiB or MiB; above zero |
| `backoff-base` | fixed | `5s` | first wait after a failure |
| `backoff-cap` | fixed | `5m` | longest wait after a failure |
| `retries` | fixed | `3` | times a failed request is retried |
| `error-run` | fixed | `5` | error answers in a row that set off a back-off wait and a health check |
| `max-requests` | flag, file | `50000` | requests after which the run stops |
| `max-runtime` | flag, file | `2h` | time after which the run stops |
| `relogin-window` | fixed | `60s` | time after a login within which a 401 sets off no other |
| `latency-factor` | fixed | `1` | times the previous request's time to wait after its end; 0 turns it off |
| `health-fails` | fixed | `3` | failed health checks in a row that stop the run |
| `max-unhealthy` | fixed | `10m` | cumulative unhealthy time that stops the run |
| `probe-timeout` | fixed | `270s` | time allowed to each probe |
| `no-probes` | flag, file | `false` | send no probe |
| `only` | flag, file |  | the part of the service to capture: paths under /redfish/v1, comma-separated, each with all under it; a segment that is * stands for any one, and a path with a query is that one answer |
| `family` | flag, file |  | the platform family, of the roost or built in: its seeds are added and its relay systems named |
| `roost` | flag, `TYTO_ROOST`, file |  | the roost the run is for; read on each run, never recorded in the capture |
| `log-pages` | file | `2` | pages fetched after the first, per log entry collection |
| `log-entries` | file | `20` | entry resources fetched per log entry collection |
| `max-members` | file | `2000` | members followed per collection over all its pages, but for log entry collections, Registries and JsonSchemas |
| `max-links` | file | `500000` | links the crawl holds before the run stops; above zero |
| `max-link-bytes` | file | `256MiB` | bytes of link text the crawl holds before the run stops, in bytes, KiB or MiB; above zero |
| `pass2` | flag, file | `default` | what the second pass fetches again: default, all or none |
| `pass2-delay` | file | `60s` | wait before the second pass |
| `pass2-changes` | fixed | `10000` | changes kept per resource in volatile.json |
| `user` | `TYTO_USER` |  | a credential |
| `password` | `TYTO_PASSWORD` |  | a credential |
| `key` | flag, `TYTO_KEY`, file |  | a file of 32 random bytes, private to its owner, outside any git work tree; optional: without it the run draws a key and throws it away, so its pseudonyms cannot be matched later |
| `rules` | flag, file |  | names of rule files, embedded in the binary or in the roost's sanitizer directory, comma-separated; base is always applied; those the --family file names come first |
| `denylist` | file |  | a file of words the residual scan reports, one per line |
| `waivers` | file |  | a file of waivers for residual findings |
| `keep-logs` | file | `false` | keep log entries, swept in place, instead of dropping them |
| `raw` | flag |  | write the raw capture only, and sanitize nothing |
| `insecure` | flag |  | take the target's certificate unverified when nothing pins it |
| `config` | flag |  | YAML file of flag values |
| `resume` | flag |  | a capture directory to go on with; --target is required with it, and only --max-requests, --max-runtime, --tls-fingerprint, --insecure, --roost, --key, --rules, --out, --raw and --config may be given beside them |

## `tyto capture fill`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `in` | flag |  | a sanitized capture directory or directory of IPMI dumps or of in-band output; required |
| `map` | flag |  | its map; default: \<name of --in\>.sanitize-map.jsonl beside it |
| `values` | flag |  | a YAML file with the values of variables of the map; required but with --print-variables |
| `out` | flag |  | the output, a new path; required but with --print-variables |
| `key` | flag |  | a file of 32 random bytes, private to its owner, outside any git work tree, from which the variables that --values leaves out are drawn anew; without it they stay |
| `print-variables` | flag | `false` | write the variables and what each is now as a file for --values, and nothing else |

## `tyto capture sanitize`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `in` | flag, file |  | a capture directory or directory of IPMI dumps or of in-band output; required |
| `tools` | flag, file |  | the files of --in that hold in-band output, each as FILE=TOOL, comma-separated, where TOOL is lspci, lspci-vvv, lshw.json, dmidecode or sys-devices; default: the files that have a tool's name |
| `out` | flag, file |  | the output, in the input's form; default: staged in the roost and moved into it when clean |
| `roost` | flag, `TYTO_ROOST`, file |  | the roost a default output goes into, required without --out, and whose sanitizer directory holds the rule files --rules names |
| `key` | flag, `TYTO_KEY`, file |  | a file of 32 random bytes, private to its owner, outside any git work tree; optional: without it the run draws a key and throws it away, so its pseudonyms cannot be matched later |
| `rules` | flag, file |  | names of rule files, embedded in the binary or in the roost's sanitizer directory, comma-separated; base is always applied |
| `denylist` | flag, file |  | a file of words the residual scan reports, one per line |
| `waivers` | file |  | a file of waivers for residual findings |
| `report` | flag, file |  | the report file; default \<output name\>.sanitize-report.json beside the output; inside a git work tree it must be git-ignored |
| `keep-logs` | file | `false` | keep log entries, swept in place, instead of dropping them |
| `replace-oui` | file | `false` | replace each MAC's OUI with 02:5A:5A |
| `time-shift` | file | `0s` | add this, in whole seconds, to the times that tell when the input was taken: the dates in HTTP headers, the start and end of a run, and in bodies the times that a machine's clock wrote or that a part was made at, with their copies; it hides dates as well as it can, so read the report's review before sharing; IPMI dumps, in-band output and metrics keep theirs, which it lists |
| `drop-etags` | file | `false` | drop the ETag of each body the run changed, which hashes the original values |
| `max-input` | file | `4294967296` | the most bytes a capture directory's files and bodies may total; raises 4 GiB |
| `max-body` | file | `67108864` | the most bytes of one body of a capture directory; raises 64 MiB, up to 1 GiB |
| `trace` | flag, file |  | a recorded trace directory taken with the input, sanitized with the same mapping |
| `trace-out` | flag, file |  | the trace's output, a new directory; required with --trace |
| `metrics` | flag, file |  | an exporter /metrics file taken with the input, sanitized with the same mapping |
| `metrics-out` | flag, file |  | the metrics file's output, a new file; required with --metrics |
| `config` | flag |  | YAML file of flag values |

## `tyto capture tag`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `in` | flag |  | the capture directory, raw or sanitized, which must be complete; required |
| `state` | flag |  | the states the capture shows, comma-separated, in place of any it records |
| `unit` | flag |  | the opaque label of the unit the capture is of, in place of any it records |
| `family` | flag |  | the family the capture is read as, in place of any it records |

## `tyto capture verify`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `in` | flag |  | the sanitized output: a capture directory or directory of IPMI dumps or of in-band output; required |
| `roost` | flag, `TYTO_ROOST` |  | the roost whose sanitizer directory holds the rule files the output was made with |
| `rules` | flag |  | names of rule files, embedded in the binary or in the roost's sanitizer directory, comma-separated; base is always applied; default: those the output's report lists |
| `denylist` | flag |  | a file of words the residual scan reports, one per line |
| `waivers` | flag |  | a file of waivers for residual findings |
| `max-input` | flag | `4294967296` | the most bytes a capture directory's files and bodies may total; raises 4 GiB |
| `max-body` | flag | `67108864` | the most bytes of one body of a capture directory; raises 64 MiB, up to 1 GiB |

## `tyto fw probe`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `machine` | flag |  | the emulator's machine type for the image's board; required |
| `image` | flag |  | the firmware image; required |
| `emulation` | flag |  | an emulation file whose recipe lays the image out and wires the board; without it the image is whole at 0 of one flash of its size, with one network port |
| `memory` | flag |  | the machine's memory, as 512MiB; the machine's own by default |
| `within` | flag | `5m` | stop the firmware this long after its start, at most 30m |
| `emulator` | flag | `qemu-system-arm` | the emulator program |
| `no-sandbox` | flag | `false` | run the emulator outside its sandbox, which leaves the firmware's system calls unfiltered: for macOS, the BSDs and a program built without seccomp |
| `out` | flag |  | where the report, the emulation file and the console are left |

## `tyto record`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `upstream` | flag, file |  | https://host[:port] of the BMC; required |
| `label` | flag, file |  | the label of the run, one path element; required |
| `intent` | flag, file |  | read-only or write; required. It is stated and not enforced: record verify lists the writes of a read-only run |
| `listen` | flag, file | `127.0.0.1:8443` | the loopback address to listen on |
| `out` | flag, file |  | the output directory; default captures/raw/\<label\>-\<UTC\>/ |
| `path-rules` | file |  | a YAML file listing patterns that template a path segment |
| `ca` | file |  | a PEM file of the CAs that verify the upstream |
| `insecure-upstream` | flag |  | take the upstream's first certificate and pin it for the run |
| `max-auth-failures` | fixed | `2` | refused logins after which credentials are no longer forwarded |
| `drain` | fixed | `5m0s` | how long a stop lets requests in flight run |
| `debug` | flag, file | `false` | write a debug log into the output directory |
| `config` | flag |  | YAML file of flag values |

## `tyto record ipmi`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `log` | flag |  | the file each call is logged to; required |
| `ipmitool` | flag | `ipmitool` | the ipmitool to run |

## `tyto record sanitize`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `trace` | flag, file |  | a recorded trace directory |
| `trace-out` | flag, file |  | the trace's output, a new directory; required with --trace |
| `metrics` | flag, file |  | an exporter /metrics file |
| `metrics-out` | flag, file |  | the metrics file's output, a new file; required with --metrics |
| `roost` | flag, `TYTO_ROOST`, file |  | the roost whose sanitizer directory holds the rule files --rules names |
| `key` | flag, `TYTO_KEY`, file |  | a file of 32 random bytes, private to its owner, outside any git work tree; optional: without it the run draws a key and throws it away, so its pseudonyms cannot be matched later |
| `rules` | flag, file |  | names of rule files, embedded in the binary or in the roost's sanitizer directory, comma-separated; base is always applied |
| `denylist` | file |  | a file of words the residual scan reports, one per line |
| `waivers` | file |  | a file of waivers for residual findings |
| `report` | flag, file |  | the report file; default \<output name\>.sanitize-report.json beside the output; inside a git work tree it must be git-ignored |
| `keep-logs` | file | `false` | keep log entries, swept in place, instead of dropping them |
| `replace-oui` | file | `false` | replace each MAC's OUI with 02:5A:5A |
| `time-shift` | file | `0s` | add this, in whole seconds, to the times that tell when the input was taken: the dates in HTTP headers, the start and end of a run, and in bodies the times that a machine's clock wrote or that a part was made at, with their copies; it hides dates as well as it can, so read the report's review before sharing; IPMI dumps, in-band output and metrics keep theirs, which it lists |
| `max-input` | file | `4294967296` | the most bytes a capture directory's files and bodies may total; raises 4 GiB |
| `max-body` | file | `67108864` | the most bytes of one body of a capture directory; raises 64 MiB, up to 1 GiB |
| `config` | flag |  | YAML file of flag values |

## `tyto record verify`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `denylist` | flag |  | a file of words that must not appear, one a line |
| `waivers` | flag |  | a file of waived findings, each naming its file relative to the trace |

## `tyto roost check`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `roost` | flag, `TYTO_ROOST` | `.` | the roost; the working directory by default |
| `roost-revision` | flag, `TYTO_ROOST_REVISION` |  | an opaque label of the roost's revision, shown beside its digest; at most 128 bytes of printable ASCII, with no space; none when empty |

## `tyto roost compare`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `set` | flag |  | the sets to compare, comma-separated, each \<tree\>/\<controller\>/\<level\>; every set that lists captures, by default |
| `roost` | flag, `TYTO_ROOST` | `.` | the roost; the working directory by default |

## `tyto roost device`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `roost` | flag, `TYTO_ROOST` | `.` | the roost; the working directory by default |
| `platform` | flag |  | the platform tree; required |
| `bundle` | flag |  | the bundle of the tree; the tree's only one, by default |
| `part` | flag |  | the part, a component of the platform's hardware.yaml; required |
| `machine` | flag |  | the machine of the roost whose serial number of the part is written; without it none is |
| `with` | flag |  | a YAML file of what the roost does not say |

## `tyto roost gaps`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `capture` | flag |  | a sanitized capture of the roost, by its name in captures/sanitized or its directory there; every capture of the roost by default |
| `json` | flag |  | print the gaps as one JSON object |
| `propose` | flag |  | print the YAML that would close each gap, in place of the gaps; not with --json |
| `series` | flag |  | a directory with a series.yaml and the captures that it lists: print what followed from each trouble of them, held to what the roost states, in place of the gaps; not with --capture |
| `set` | flag |  | the controller set that --series is held to, by its file in the roost, platforms/\<tree\>/controllers/\<controller\>/\<level\>.yaml; the only one whose hardware has its signals by default |
| `against` | flag |  | a directory with another series of the same troubles, as of a simulated BMC: hold --series to it in place of the roost; not with --set or --propose |
| `roost` | flag, `TYTO_ROOST` | `.` | the roost; the working directory by default |
| `denylist` | flag |  | a file of words the residual scan reports, one per line, as capture verify takes it |
| `waivers` | flag |  | a file of waivers for residual findings, as capture verify takes it |

## `tyto roost gpus`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `roost` | flag, `TYTO_ROOST` | `.` | the roost; the working directory by default |
| `platform` | flag |  | the platform tree; required |
| `bundle` | flag |  | the bundle of the tree; the tree's only one, by default |
| `with` | flag |  | a YAML file of what the roost does not say, at least mokka; required |

## `tyto roost layout`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `roost` | flag, `TYTO_ROOST` | `.` | the roost; the working directory by default |
| `json` | flag |  | print one JSON object |

## `tyto roost pci`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `roost` | flag, `TYTO_ROOST` | `.` | the roost; the working directory by default |
| `platform` | flag |  | the platform tree to write into, or that has the layout; required |
| `computer` | flag |  | the computer of its hardware that was listed; required |
| `name` | flag |  | the name of the layout, as that of the firmware level; required, but with --against |
| `from` | flag |  | where the listings were taken, in words that the file keeps; required, but with --against |
| `firmware` | flag |  | the firmware the listings were taken at, as \<kind\>[/\<class\>].\<firmware\>=\<version\>, with commas between |
| `parts` | flag |  | the components that functions are of, as \<address\>=\<component\>, with commas between |
| `replace` | flag |  | write in place of a layout of that name |
| `against` | flag |  | the name of a layout to compare the listings with, in place of writing one; with no flag but --roost, --platform, --computer and --guest |
| `guest` | flag |  | the listings to compare are of a guest that is shown the layout |

## `tyto roost scaffold`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `capture` | flag |  | a sanitized capture of the roost: its name in captures/sanitized, or its directory there; required |
| `platform` | flag |  | the name of the platform tree to write, which must not be there; required |
| `machine` | flag |  | the name of a machine to write too, from the capture's answers, which must not be there; the tree's set then lists it beside the capture |
| `roost` | flag, `TYTO_ROOST` | `.` | the roost; the working directory by default |
| `denylist` | flag |  | a file of words the residual scan reports, one per line, as capture verify takes it |
| `waivers` | flag |  | a file of waivers for residual findings, as capture verify takes it |

## `tyto serve`

| Setting | Given by | Default | Meaning |
| ------- | -------- | ------- | ------- |
| `replay` | flag, file |  | the capture directory to serve, or to model with --platform; with --platform alone, the tree's own capture is served |
| `family` | flag, file |  | the capture's controller family; the one the capture records, by default; only with --replay |
| `roost` | flag, `TYTO_ROOST`, file |  | the roost whose families load beside tyto's own |
| `roost-revision` | flag, `TYTO_ROOST_REVISION`, file |  | an opaque label of the roost's revision, shown beside its digest; at most 128 bytes of printable ASCII, with no space; none when empty |
| `addr` | flag, file | `:8443` | the Redfish listener's host:port |
| `admin-addr` | flag, file | `127.0.0.1:9443` | the operator listener's address:port, which has no name, or unix: and the whole path of a socket |
| `ipmi-addr` | flag, file | `:8623` | the IPMI over LAN listener's host:port, over UDP; only where the platform serves it, or the BMC is emulated |
| `admin-token` | `TYTO_ADMIN_TOKEN` |  | a credential |
| `admin-cert` | flag, file |  | file of the certificate the operator listener shows, in PEM with its chain, which has it speak TLS; read again at each connection, so that it may be replaced while the node runs; needs --admin-key; not at a unix socket |
| `admin-key` | flag, file |  | file of the key of --admin-cert, in PEM, read again with it |
| `admin-token-file` | flag, file |  | file of the operator API's token, in place of TYTO_ADMIN_TOKEN, made with a new token if it is not there, and read again at each request, so that it may be replaced while the node runs |
| `admin-read-token` | `TYTO_ADMIN_READ_TOKEN` |  | a credential |
| `admin-read-token-file` | flag, file |  | file of up to 64 tokens of the operator API that may only read, one per line, in place of TYTO_ADMIN_READ_TOKEN, read again at each request, so that one may be added or ended while the node runs |
| `accounts` | flag, file |  | file of the accounts that may log in, one user:password:role per line; over the settings file; with none, one Administrator is generated, unless the bmc is emulated, whose firmware has its own |
| `insecure-files` | flag, file | `false` | take the files of --accounts, --admin-token-file, --admin-read-token-file, --admin-key and, where it holds hmc-password, --vm even where their group or others can read or write them |
| `count` | flag, file | `1` | the number of nodes to serve, from 1 to 64 |
| `deployment-id` | flag, file |  | the deployment the nodes' identities are drawn for; with --count above 1, or set, each node serves its own |
| `node-number` | flag, file | `1` | the number in the deployment of the first node served, whose identity it takes, so that nodes started one by one differ; with --count, up to 64; needs --deployment-id |
| `identity` | flag, file |  | YAML file of numbers that the nodes start with, real ones too: under nodes, by the node's number and the part, serial, part-number, uuid, guid, mac.\<port\> and guid.\<port\>, as machine-replace takes them, or by the path of a Redfish resource, mac, serial, part-number and uuid, as machine-identity takes them; what is left out follows from an address given or is as without the file; only with a modelled node |
| `place` | flag, file |  | the value every node shows at a place that the platform's placement names, as slot=12 or slot=12,index=11; one not given shows as captured |
| `test-ca` | flag, file | `false` | attest with a test CA whose root is drawn from --deployment-id: the certificates and signed measurements of the parts a platform measures are re-signed under it; the operator API gives its root |
| `inventory` | flag, file |  | the file to write each node's record to |
| `alarms` | flag, file | `on` | on, or off to start every alarm of a modelled node's machine turned off, which tells nothing until the operator API turns it on |
| `graphql` | flag, file | `true` | have the operator API of a modelled node answer questions in GraphQL, each of which takes some memory while it is answered |
| `replay-writes` | flag, file | `refuse` | what a write does: refuse, as the family refuses it, or pin, stored as an operator pin |
| `platform` | flag, file |  | the platform tree of --roost to model the capture on |
| `bundle` | flag, file |  | the bundle of the --platform tree the node runs; the tree's only one, by default |
| `scenario` | flag, file |  | the scenario of --roost to serve at its start: the machine's tree at the bundle it names, with the machine's own capture; excludes --replay, --platform, --bundle and --family |
| `machine` | flag, file |  | the machine the scenario starts; the only one it applies to, by default; only with --scenario |
| `vm` | flag, file |  | YAML file that has the node run the host of the computer its BMC powers as a virtual machine: qemu (the program, required unless --emulate is given: then the host runs as a virtual machine only where it is), architecture (the host's, x86-64 by default, or aarch64), code and vars (the firmware's code and variables template, both or neither; beside the program by default), memory (MiB, 2048 by default), processors (2 by default), disk (MiB of each disk made, 1024 by default), accelerator (kvm, without which the start is refused, or tcg, software emulation; if left out, the system's own where it can be had, else tcg), directory (the node's files, required) and network (where the first network card leads: tap, or the unrestricted user network with tftp, bootfile and http; nowhere if left out) or in its place cards (where each card leads, by its Id: these, a pair of unix sockets, or nowhere, the speed it shows, and its model, virtio or e1000e), unlisted-cards (cards that Redfish shows nothing of, each with mac, socket and peer), slots (by number, 1 to 8, vfio-user: the socket on which another program serves the PCI device in that slot of the guest, functions: the count of its virtual functions and the vfio-user of each, %f in it its number, and part: the part of the machine that the device comes and goes with, or none), virtio-console (the socket at which another program listens for a console of the guest beside the serial ports), virtio-ports (serial ports of the guest, each with name and the socket at which another program listens), orders (the socket at which another program has orders for the computer), state-port (true for a port on which the guest reads the state of its machine), pci-layout (true to show the guest the PCI layout that the platform tree has of the computer), and hmc-user and hmc-password (the account the bmc logs in to an hmc --emulate runs with, by Basic authentication on each request it relays, never with the client's own login; without them the hmc is asked with no login, and answers only what its firmware serves without one); only with a modelled node whose BMC powers a computer that has a host. The program runs in its seccomp sandbox, which denies it spawning, raising its privileges, setting its resources and what is obsolete: Linux alone has it |
| `host-program` | flag, file |  | a program that the node runs as the software of the host of the computer its BMC powers, from the end of each boot until that host shuts down, is reset or loses its power: a path, or a name looked up on the path of programs. It is given no arguments; TYTO_NODE, TYTO_COMPUTER, TYTO_SERIAL and TYTO_UUID in its environment say which host it is, and its standard streams are the host's serial console. It runs as you do, in no sandbox. What it started ends with it, but for a process of another user, as sudo starts one, what a daemon runs for it, as a container, and, on any system but Linux, what left its process group. Only with a modelled node whose BMC powers a computer that has a host; excludes a --vm file that gives qemu |
| `no-sandbox` | flag, file | `false` | run the --vm program and the --emulate emulator outside their sandbox, which leaves the firmware's system calls unfiltered: for macOS, the BSDs and a program built without seccomp; only with --vm or --emulate |
| `emulate` | flag, file |  | the controllers to run from their own firmware images in an emulator, as the platform tree's emulation file for each says: bmc, hmc, or both as bmc,hmc. The node still listens on --addr and --ipmi-addr and hands what comes, unread, to an emulated bmc's own services, so that only faults of a connection or a datagram apply, and the operator's calls on the simulated controller are refused. An emulated hmc answers what the bmc relays to it. Needs --image and --vm, whose file gives emulator (the program that runs the image, required) and directory (required); only with a modelled node. The emulator runs in its seccomp sandbox, which Linux alone has: elsewhere give --no-sandbox |
| `image` | flag, file |  | the firmware image of each controller --emulate runs, as bmc=FILE or bmc=FILE,hmc=FILE; one that the emulation file does not list runs too, with a warning |
| `seed` | flag, file |  | the node's seed, in hex, from which every draw is made, so that a run repeats: session ids and tokens, IPMI sessions, the draws of protocol faults and of desync. Two runs of one seed repeat each other, so a login recorded in one works in the other; drawn afresh for each node where not given; status reports it |
| `end-with-stdin` | flag, file | `false` | end the run, as SIGTERM does, once standard input ends, which it reads and drops: a program that holds the other end of a pipe has the node end with it, however it ends itself |
| `config` | flag |  | YAML file of flag values |
