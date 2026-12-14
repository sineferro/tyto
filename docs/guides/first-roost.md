# Your first roost

This guide builds a roost from nothing: one family, one machine, the platform tree that models it, a sanitizer rule
file and a scenario. Every value in it is made up, in the shapes of tyto's own test roost, `testing/roost/`. Each
step ends with `tyto roost check`, which exits 0 when the roost holds together. [roost.md](../reference/roost.md)
lists every key; [glossary.md](../reference/glossary.md) defines the terms. With a sanitized capture in hand,
[author.md](author.md) writes the platform tree's files for you.

Build tyto first, from the repository root:

```
go build -o tyto .
```

The commands below run `tyto` from your path; use `./tyto` if you did not install it. Make each directory
the first time a step names it.

## 1. Make the roost

```
$ tyto roost init site
$ find site | sort
site
site/families
site/.gitignore
site/platforms
site/roost.yaml
$ tyto roost check site
$ echo $?
0
```

`roost.yaml` marks the directory a roost. The `.gitignore` keeps `captures/raw/` and `captures/sanitized/` out of the
roost's history: if the roost is a git repository, raw captures never enter it.

## 2. Write a family

A family is how one controller family answers. It overlays tyto's `dmtf` baseline and adds what the BMC does that the
baseline does not say. Every value names where it came from in `from`; `manual` means written by hand, from a manual
or from watching the BMC.

A node that models a machine judges writes. The `dmtf` baseline gives an answer for each write the node may refuse, as
`provisional`, and a run's status lists each one it uses; a family gives a write form only where its BMC answers
otherwise. The `roles` name the resources scenarios use by role.

Write `site/families/example.yaml`:

```yaml
apiVersion: tyto/v1
kind: Family
baseline: dmtf
roles:
  system: /redfish/v1/Systems/1
```

```
$ tyto roost check site
$ echo $?
0
```

## 3. Write a machine

A machine is the BMC as plain data: each resource it serves, the controller that answers it, and how that controller
writes its head. Values such as `${length}` are filled in as each answer is written. This machine has a service root,
a session collection and one system that can be powered off.

Write `site/machines/unit1.yaml`:

```yaml
apiVersion: tyto/v1
kind: Machine
family: example
platformId: unit
styles:
  bmc:
    etag: {digits: 20, quoted: true}
    contentType: application/json
    headers:
      - [Content-Type, "${type}"]
      - [Content-Length, "${length}"]
      - [ETag, "${etag}"]
      - [Allow, "${allow}"]
      - [Date, "${date}"]
errors:
  empty: {headers: [[Content-Length, "${length}"], [Date, "${date}"]]}
answers:
  missing: [{under: "", form: empty}]
resources:
  - path: /redfish/v1
    style: bmc
    allow: GET
    build: ServiceRoot
    version: v1_22_0
    body:
      Id: RootService
      Name: Root Service
      Systems: {"@odata.id": /redfish/v1/Systems}
      Links: {Sessions: {"@odata.id": /redfish/v1/SessionService/Sessions}}
  - path: /redfish/v1/SessionService/Sessions
    style: bmc
    allow: GET, POST
    collection: {type: SessionCollection, name: Sessions}
  - path: /redfish/v1/Systems
    style: bmc
    allow: GET
    collection: {type: ComputerSystemCollection, name: Systems, members: [/redfish/v1/Systems/1]}
  - path: /redfish/v1/Systems/1
    style: bmc
    allow: GET
    build: ComputerSystem
    version: v1_29_0
    body:
      Name: System
      PowerState: "On"
      Actions:
        "#ComputerSystem.Reset":
          target: /redfish/v1/Systems/1/Actions/ComputerSystem.Reset
          ResetType@Redfish.AllowableValues: ["On", ForceOff]
```

```
$ tyto roost check site
$ echo $?
0
```

The next step gives the machine a platform tree, which models the hardware behind the data, so that its power state
moves when a client resets it.

## 4. Write the platform tree

A platform tree models one kind of machine: its controllers, their levels, the hardware behind them, and a controller
set for each controller at each level. This tree has one controller, the BMC, at one level, `L1`.

Write `site/platforms/unit/topology.yaml`:

```yaml
apiVersion: tyto/v1
kind: Topology
controllers:
  bmc: {family: example, exposed: [oob], levels: [L1]}
```

A bundle names a level for every controller. Write `site/platforms/unit/bundles/b1.yaml`:

```yaml
apiVersion: tyto/v1
kind: Bundle
controllers: {bmc: L1}
```

The hardware has one computer, `host`, fed from a port the node does not control. The BMC powers it. Its statechart
says the host has a power region and a boot progress, and which events from above it passes on. Write
`site/platforms/unit/hardware.yaml`:

```yaml
apiVersion: tyto/v1
kind: Hardware
sku: unit
computers:
  host: {}
power:
  sources: {feed-a: {external: true}}
  graph: {feed-a: []}
wiring:
  bmc: {power: host}
statechart:
  host:
    regions: [power, boot-progress]
    parentEvents: {ac-loss: propagate, ac-restore: propagate, standby: propagate, host-reset: propagate,
      dc-cycle: propagate, ac-cycle: propagate}
```

The BMC's set at `L1` is one file, `controllers/bmc/L1.yaml`. Its `captures` list names, first, the roost machine whose
capture it is
served from. Its `capabilities` switch on the `reset` capability, so that a `ComputerSystem.Reset` acts on the host. Its
`stated` rows bind the system's `PowerState` to the host's power region, so it shows what the machine does. The family
reads no image name, so the set has no `key`. Write `site/platforms/unit/controllers/bmc/L1.yaml`:

```yaml
apiVersion: tyto/v1
kind: ControllerSet
captures: [{machine: unit1}]
capabilities:
  reset: {}
stated:
  - {at: "/redfish/v1/Systems/1#/PowerState", source: host.power}
```

The set names `unit1`, but `unit1` does not yet name the tree, so the check refuses the capture:

```
$ tyto roost check site
tyto roost check: platforms/unit lists a capture of a machine or switch that does not hold
$ echo $?
4
```

Add `platform: unit` to `site/machines/unit1.yaml`, below `platformId: unit`:

```
$ tyto roost check site
$ echo $?
0
```

The check now loads the tree for each bundle and admits the machine on it, as `tyto serve` would. Had the family left
out a write form, this is where it would fail:

```
tyto roost check: machines/unit1.yaml is refused: the family's profile gives no form for a write the node must answer
```

## 5. Add a sanitizer rule file

tyto's own `base` rules decide what a capture's sanitizer replaces. A roost may add rules for properties its BMCs hold
that `base` does not know, and a family names the files its captures apply. A roost's rule may only `replace`, so it
can only make sanitizing stricter.

Write `site/sanitizer/site.yaml`:

```yaml
apiVersion: tyto/v1
kind: SanitizerRules
revision: 1
properties:
  - {property: InventoryLabel, action: replace, class: serial}
```

Add `sanitizerRules: [site]` to the end of `site/families/example.yaml`:

```
$ tyto roost check site
$ echo $?
0
```

A rule that loosens is refused. Had the rule said `action: keep`:

```
tyto roost check: sanitizer rules: file site has a rule with an action that is missing or not allowed
```

## 6. Write a scenario

A scenario is plain-data steps that run on every machine that has what it `needs`. This one powers the system off and
waits for it to show off. `{system}` is the family's role.

Write `site/scenarios/power-off.yaml`:

```yaml
apiVersion: tyto/v1
kind: Scenario
needs: [reset]
roles: [system]
steps:
  - session:
      login: admin
      requests:
        - {method: GET, path: "{system}", expect: {at: {/PowerState: "On"}}}
        - {method: POST, path: "{system}/Actions/ComputerSystem.Reset", body: {ResetType: ForceOff},
           expect: {outcome: ok}}
  - wait: {request: {method: GET, path: "{system}"}, expect: {at: {/PowerState: "Off"}}, polls: 60, every: 1s}
```

```
$ tyto roost check site
$ echo $?
0
```

`roost check` holds the scenario to its form and to the roost. To run it on every machine that offers `reset`, use the
scenario runner from the repository root:

```
$ make scenarios ROOST=/path/to/site
...
scenarios: power-off unit1 pass
```

`make scenarios` fails a scenario that runs on no machine, so write the machine before the scenario that needs it.
[run-scenarios.md](run-scenarios.md) reads its output.

## 7. Serve it

The roost's platform tree is now a node. Give it an accounts file and an operator token, and name the tree:

```
$ (umask 077; echo 'admin:example-password-1:Administrator' > accounts)
$ export TYTO_ADMIN_TOKEN=$(head -c 24 /dev/urandom | base64)
$ tyto serve --roost site --platform unit --accounts accounts --addr 127.0.0.1:8443 --admin-addr 127.0.0.1:9443
redfish 127.0.0.1:8443
admin 127.0.0.1:9443
```

The token stays exported in that shell, and any other tyto command run there refuses it as a variable it does not
read: run the others from another shell, or `unset TYTO_ADMIN_TOKEN` first.

From another terminal, `curl -sk -u admin:example-password-1 https://127.0.0.1:8443/redfish/v1/Systems/1` answers the
machine's system, and `PowerState` moves when a client resets it. Stop the node with Ctrl-C. [serve.md](serve.md) and
[test-a-tool.md](test-a-tool.md) go on from here.

## Where next

- [roost.md](../reference/roost.md) lists every key of every file, and what `roost check` refuses.
- [capabilities.md](../reference/capabilities.md) lists the capabilities a set can switch on.
- [capture.md](capture.md) records a real BMC into the roost, to model it on a platform tree in place of a hand-written
  machine.
- The test roost, `testing/roost/`, holds larger shapes: a BMC relaying a second controller (`relay`), firmware levels
  across two bundles (`levels`), staged BIOS settings (`stage`) and virtual media (`media`).
