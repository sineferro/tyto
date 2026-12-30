# Characterize a machine, start to finish

Characterizing a machine is a loop: capture its Redfish service, sanitize and verify the capture, write a platform tree
and a machine from it, check the roost, serve the model, run scenarios on it and hold it to a gates file, and compare
what tyto serves with what was captured. Then you fill in what the capture could not say and go round again. Each step
has a guide of its own; this one walks the whole loop once, so you can see how the steps fit before you take a unit
through it.

No hardware is needed. The unit here is a node that `tyto serve` makes from tyto's artificial test roost,
`testing/roost/`, standing in for a BMC. Capturing it leaves what capturing a real unit leaves, but nothing in it was
measured on a real machine, and nothing this page shows says how closely a model follows one.

Run the commands from the root of a tyto checkout, with `tyto` on your path (`go build` writes it), in bash. The roost
goes in `~/lab`. Each block shows what the commands print on standard output; their logs, on standard error, are
left out, and a line `...` stands for lines left out. A command that exits other than 0 is followed by `echo $?`.

## 1. Make a roost and give it a family

```
$ tyto roost init ~/lab
$ cp testing/roost/families/relayed.yaml ~/lab/families/
```

A roost holds one site's data. A family says how one controller family answers. You write it by hand for a real unit, as
[first-roost.md][roost: first-roost.md] does; here the family is the test roost's own, the one its stand-in unit belongs
to.

## 2. Start the stand-in unit

```
$ (umask 077; echo 'admin:example-password-1:Administrator' > ~/lab-accounts)
$ TYTO_ADMIN_TOKEN=example-operator-token-1 tyto serve --roost testing/roost --platform relay \
    --accounts ~/lab-accounts --addr 127.0.0.1:18443 --admin-addr 127.0.0.1:18444 &
redfish 127.0.0.1:18443
admin 127.0.0.1:18444
```

The `relay` tree is a BMC with a second controller behind it. The token and the password are examples, fit only for a
node on loopback; [serve.md](serve.md) says what a node needs. Where another program has one of the two ports, `serve` prints
no `redfish` line, says `tyto serve: cannot listen on --addr`, or that the operator API's address is in use, and exits 2: take free ports, and give the
same ones in the steps after this. Go on only once both lines are there, or the next step captures whatever else listens at
that address. With a real unit you skip this step, and read
[security.md](../security.md) first.

## 3. Capture it

```
$ cat > ~/lab-fast.yaml <<'EOF'
interval: 1ms
pass2-delay: 1s
EOF
$ TYTO_USER=admin TYTO_PASSWORD=example-password-1 tyto capture --target https://127.0.0.1:18443 --insecure --label unit1 \
    --family relayed --roost ~/lab --raw --out ~/lab/captures/raw/unit1 --config ~/lab-fast.yaml
$ kill %1
```

The capture is read-only and paced. The config file speeds it up for a node on loopback; leave the pacing at its
defaults for a real BMC. `--insecure` takes the node's own certificate, made for its run, unverified; pin a real BMC's
with `--tls-fingerprint` instead. `--family` adds the family's seeds to the crawl and records the family, which a
platform tree, `tyto roost gaps` and `tyto roost scaffold` need. A capture taken without it, or with the wrong one, gets its
family afterwards with `tyto capture tag --in DIR --family relayed`, before gaps or scaffold read it. `--raw --out`
keeps the raw capture under a name of your choosing and sanitizes nothing yet. Without them, `tyto capture` sanitizes as
it goes, into a name stamped with the time. [capture.md][roost: capture.md] has every flag, and how to record the states
a unit was in with `--state` or, afterwards, `tyto capture tag`.

A raw capture stays on the machine where it was taken. The roost's `.gitignore` keeps `captures/raw/` out of its history.

## 4. Sanitize and verify

```
$ tyto capture sanitize --in ~/lab/captures/raw/unit1 --roost ~/lab
tyto capture sanitize: report /home/you/lab/captures/sanitized/unit1.sanitize-report.json
tyto capture sanitize: review the report before sharing the output
tyto capture sanitize: no rule knows what 30 texts of the output hold: read them in the report's kept
$ tyto capture verify --in ~/lab/captures/sanitized/unit1 --roost ~/lab
$ echo $?
0
```

Sanitize writes the capture to `captures/sanitized/unit1`, with its report beside it. Read the report: it says what was
replaced and dropped, by location, never by value. `capture verify` scans the output again and exits 0 when nothing is
left. Here sanitize draws a key of its own; give `--key` to keep the same pseudonyms across captures of one site.

## 5. Scaffold the platform tree and the machine

```
$ tyto roost scaffold --roost ~/lab --capture unit1 --platform unit1 --machine unit1
machines/unit1.yaml
platforms/unit1/bundles/b1.yaml
platforms/unit1/controllers/bmc/L1.yaml
platforms/unit1/controllers/satellite/L1.yaml
platforms/unit1/divergences.yaml
platforms/unit1/hardware.yaml
platforms/unit1/topology.yaml
```

Scaffold writes the repetitive files from the capture, as new files only: the topology, with the relayed controller
behind the BMC; the hardware; a bundle; a controller set for each controller; and, with `--machine`, the machine, the
plain data scenarios run on. What the capture cannot give, such as the host's timings and the signals behind its
readings, is written as a stand-in, and a served node lists each as provisional. [author.md][roost: author.md] says what each
file holds.

A server's PCI functions are in no Redfish capture. `tyto roost pci` writes them into the tree from what `lspci` or sysfs lists
on the server: [the PCI layout][roost: PCI layout] of roost's guide has the commands. With `pci-layout: true` a
host that is run as a virtual machine [shows them to its guest](serve.md#the-pci-layout-in-the-guest).

## 6. List what the roost does not yet say

```
$ tyto roost gaps --roost ~/lab
unit1	answer-form	families/relayed.yaml	1	/defaults/errors/notFound
unit1	answer-form	families/relayed.yaml	1	/defaults/sessions/unauthorized
unit1	error-form	families/relayed.yaml	3	/defaults/errors/code
unit1	error-form	families/relayed.yaml	3	/defaults/errors/envelope
unit1	error-form	families/relayed.yaml	3	/defaults/errors/messageId
unit1	quantity	platforms/unit1/controllers/satellite/L1.yaml	1	/redfish/v1/Systems/Board_0/Processors/Accel_1/Ports/Link_0/Metrics#/RXBytes
unit1	quantity	platforms/unit1/controllers/satellite/L1.yaml	1	/redfish/v1/Systems/Board_0/Processors/Accel_1/Ports/Link_0/Metrics#/TXBytes
$ echo $?
1
```

`gaps` exits 1 when it lists gaps, and 0 when it has none to list but answers it counts as `known`; neither is a
failure. Each line here is a place a file could say more: the capture shows errors and refusals whose form the family
leaves to its baseline, so they are gaps until you state them, and two counters the capture shows have no signal a
scaffold can hold a reading in, so no row of the set binds them. The set scaffold wrote lists the capture, and the
machine beside it, so `gaps` holds the set's bindings to the capture. [author.md][roost: author.md] lists the classes. Closing
gaps and replacing stand-ins with what you know of the machine is the hand-written part of the loop.

## 7. Check the roost

```
$ tyto roost check ~/lab
...
$ echo $?
0
```

`tyto roost check` reads every file and holds each to the rest, as a node would at its start. Run it after every edit. On a
roost that passes it prints one line first, `roost sha256:<hex>`: the digest of the roost's own files, which moves with
every edit and names, in a report, the roost it was made on. `--roost-revision` adds a label of your own beside it;
`make scenarios` and `make gate` fill one in from `git describe` of the roost, when the roost is a git work tree of its own.

## 8. Serve the model

```
$ TYTO_ADMIN_TOKEN=example-operator-token-1 tyto serve --roost ~/lab --platform unit1 \
    --accounts ~/lab-accounts --addr 127.0.0.1:18443 --admin-addr 127.0.0.1:18444 &
redfish 127.0.0.1:18443
admin 127.0.0.1:18444
```

The platform tree is now a node a tool can be tested against; [test-a-tool.md](test-a-tool.md) does that, and
[operator.md](operator.md) reads its status, which lists the stand-ins. Stop it when you are done:

```
$ kill %1
```

## 9. Run a scenario

```
$ mkdir ~/lab/scenarios
$ cat > ~/lab/scenarios/power-button.yaml <<'EOF'
apiVersion: roost/v1
kind: Scenario
roles: [system]
steps:
  - request: {login: admin, method: GET, path: "{system}", expect: {at: {/PowerState: "On"}}}
  - operator: {act: machine-button-hold, body: {computer: host}}
  - wait: {request: {method: GET, path: "{system}"}, expect: {at: {/PowerState: "Off"}}, polls: 10, every: 5s}
EOF
$ make scenarios ROOST=$HOME/lab
...
scenarios: power-button unit1 pass
```

The scenario holds the machine's power button and waits for the system to go off. It runs on every machine of the
roost that has what it needs. [scenarios.md](scenarios.md) writes scenarios.

## 10. Hold the roost to a gates file

```
$ cat > ~/lab-gates.txt <<'EOF'
LAB T-X-001: power-button
EOF
$ make gate ROOST=$HOME/lab GATES=$HOME/lab-gates.txt
...
T-X-001	pass	machines=unit1 (roost's own)
...
passed	power-button
...
```

A gates file names cases and the scenarios that carry each; a case passes when its scenarios do, and a case whose
scenarios the roost lacks is pending. [run-scenarios.md](run-scenarios.md) reads the rest of what `make gate` prints.

## 11. Compare what is served with what was captured

```
$ tyto roost compare ~/lab
unit1/bmc/L1: same
```

Compare serves each set as `tyto serve` would, captures the node with tyto's own capture, and holds every answer to the
capture the set lists first: here the sanitized capture, which the machine beside it was copied from. `same` says tyto
serves what the capture holds. It says nothing of the hardware the capture was taken from. A difference is reported by
path, class and count, never by value; [compare.md](compare.md) lists the classes.

## Round again

Each pass through the loop leaves the roost saying more: state a gap in the family or the tree, replace a stand-in,
take another capture in another state, then check, run the scenarios and compare again. When you are done with this
walk-through, remove `~/lab`, `~/lab-accounts`, `~/lab-fast.yaml` and `~/lab-gates.txt`.

[roost: author.md]: https://github.com/sineferro/roost/blob/main/docs/guides/author.md
[roost: PCI layout]: https://github.com/sineferro/roost/blob/main/docs/guides/characterize.md#the-pci-layout
[roost: capture.md]: https://github.com/sineferro/roost/blob/main/docs/guides/capture.md
[roost: first-roost.md]: https://github.com/sineferro/roost/blob/main/docs/guides/first-roost.md
