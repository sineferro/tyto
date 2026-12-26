# Test a tool against a node

This guide tests a management tool, one that reads or controls a BMC through the Redfish API, against a node `tyto
serve` runs in place of the machine. For a tool that talks IPMI, read [the IPMI guide](ipmi.md) beside it. It starts a
node, points the tool at it, makes the node misbehave in ways tyto models, and reads what the node says about the run.
The tool here is `curl`, a stand-in for yours, so every command can be tried as written.

[serve.md](serve.md) says how to start and stop a node and [operator.md](operator.md) lists every operator act. This page
puts them together in the order a test uses them.

## 1. Start a node

You need a roost with a platform tree to serve, an accounts file and a token. The tyto checkout's test roost,
`testing/roost`, is artificial and will do; a roost of your own works the same way ([first-roost.md][roost: first-roost.md]).
Build tyto with `go build -o tyto .` in the checkout, and put it on your path or write `./tyto`. The commands below run from
the checkout's root, which is where `testing/roost` is.

```
$ (umask 077; echo 'admin:example-password-1:Administrator' > accounts)
$ export TYTO_ADMIN_TOKEN=$(head -c 24 /dev/urandom | base64)
$ tyto serve --roost testing/roost --platform boot --accounts accounts --addr 127.0.0.1:8443 --admin-addr 127.0.0.1:9443
redfish 127.0.0.1:8443
admin 127.0.0.1:9443
```

It runs until stopped, so run it in the background and keep its process id to stop it with `kill -INT`, or give it its
own terminal and export the same token in the one you type the rest in. A node serves the roost's machine: a
`--platform` node models it, so its power and boot move as its platform tree states, and a `--replay` node serves a
capture and never moves.

In the examples below, `R` is the Redfish address, `O` the operator API and `AUTH` its token header:

```
R=https://127.0.0.1:8443
O=http://127.0.0.1:9443/admin/v1
AUTH="Authorization: Bearer $TYTO_ADMIN_TOKEN"
```

## 2. Point the tool at it

The tool sees a BMC on `127.0.0.1:8443`, with the account of the accounts file. The node's certificate is made for the run,
so the tool must trust it or skip the check, as `-k` does.

```
$ curl -sk -u admin:example-password-1 $R/redfish/v1/Systems/1 | grep -o '"PowerState":"[A-Za-z]*"'
"PowerState":"On"
```

A tool that logs in with a session works the same way: the node answers the session service as the machine's family
does. Whatever the tool does is logged, and the operator can read it:

```
$ curl -s -H "$AUTH" $O/requests
```

lists each request with its method, path, query, authentication, status and times. A request that a fault or a pin
changed is marked.

## 3. Act as the machine

An operator **act** changes the machine or the node's clock while the tool runs. A modelled node takes the machine's acts
(`machine-button`, `machine-ac-loss`, `controller-reset` and the rest of [the table](operator.md#the-calls)); a replay
takes only the clock, pins and faults. Time passes on the node's clock, so a test steps it and never sleeps:

```
$ curl -s -o /dev/null -w '%{http_code}\n' -H "$AUTH" -d '{"computer": "host"}' $O/machine/button-hold
204
$ curl -s -H "$AUTH" -d '{"by": "10s"}' $O/clock/advance
{"now":"...","scale":1}
$ curl -sk -u admin:example-password-1 $R/redfish/v1/Systems/1 | grep -o '"PowerState":"[A-Za-z]*"'
"PowerState":"Off"
```

The tool sees the host power off, after the delay the model gives. The names in a body (`host`, `feed-a`, `bmc`) are the
platform tree's, and a name the machine does not have answers 400. [operator.md](operator.md) works the button and its hold, the AC
loss and a snapshot through.

To test a tool across a firmware level change, `level` moves a modelled node to another bundle of its platform tree on the
same addresses, keeping the machine's state but for the firmware the bundle states, and dropping the sessions: the tool
reads the new level's forms after it logs in again. A node whose firmware an update realised moves by itself in the
same way, to the bundle whose firmware
versions are the machine's.

A platform whose firmware only goes forward says so in a `firmware-steps.yaml`, and a tool that pushes an image which would
take the machine back, or past the next bundle, is refused in the form the file's `refusal` names, with no slot written:
the test roost's `downgrade-blocked` scenario pushes one image that leaves the bundle the node is at for an earlier one,
which is refused, and one that goes forward, which is taken.

## 4. Break the protocol

A **fault** changes how the node answers the requests it matches, to test how the tool copes. This one answers the next
read of the Systems collection with 503, and the tool meets it:

```
$ curl -s -H "$AUTH" -d '{"kind": "status", "status": 503, "path": "/redfish/v1/Systems", "count": 1}' \
      $O/protocol/faults/add
{"id":1,"kind":"status","path":"/redfish/v1/Systems","probability":1,"count":1,"status":503,"body":"error",...}
$ curl -sk -u admin:example-password-1 --retry 2 --retry-delay 0 -o /dev/null -w '%{http_code}\n' $R/redfish/v1/Systems
200
```

`curl` is refused once and retries, so it ends with 200. The request log shows both answers, the first marked with the
fault. The kinds are:

| Kind | What the tool sees |
|---|---|
| `status` | the given status, 200 to 599, instead of an answer; `retryAfter` and `body` are optional |
| `latency` | the answer after `delay`, counted on the node's clock |
| `reset` | the connection reset, unanswered |
| `tls` | a TLS alert record sent in the clear, in place of the answer |
| `truncate` | the answer cut after `bytes` of body, though its whole length was declared |
| `hang` | no answer until the tool gives up; with `bytes`, part of the answer is sent first |
| `expire` | the session the request presents ends before the request is answered |
| `stale-etag` | an ETag that no longer names its body |
| `ipmi-latency` | over IPMI, the answer after `delay` |
| `ipmi-drop` | over IPMI, no answer, though the command was carried out |
| `ipmi-code` | over IPMI, the completion code `code` in place of an answer |
| `ipmi-truncate` | over IPMI, an answer cut after `bytes` of data |
| `ipmi-expire` | over IPMI, no answer to a request in a session, as the session has ended |

A fault matches by `method` and `path`, which is a pattern (`/redfish/v1/*`), or, for a kind of IPMI, by `netFn` and
`command`; with neither it matches every request of its surface. [ipmi.md](ipmi.md#faults) says more of those of IPMI. A
fault applies with `probability` (1 by default) and at most `count` times, and `window` bounds it in time on the node's
clock: `{"after": "1m", "for": "10m"}` starts a minute from when the fault was added and lasts ten. The members of each
kind are in [operator-api.json](../reference/operator-api.json). List the faults in force with `GET protocol/faults`,
which also says how often each applied, and remove them with `protocol/faults/clear`:

```
$ curl -s -H "$AUTH" -d '{"all": true}' -w '%{http_code}\n' $O/protocol/faults/clear
204
```

## 5. Pin a value

A **pin** holds one value of one resource, whatever the machine does, so a test can put the tool in front of a reading it
needs. A pin names the controller that answers, the path and a JSON pointer in the body:

```
$ curl -s -H "$AUTH" -d '{"controller":"bmc","path":"/redfish/v1/Systems/1","pointer":"/Name","value":"pinned"}' \
      $O/pins/set
$ curl -sk -u admin:example-password-1 $R/redfish/v1/Systems/1 | grep -o '"Name":"[^"]*"'
"Name":"pinned"
$ curl -s -H "$AUTH" -d '{"controller":"bmc","path":"/redfish/v1/Systems/1","pointer":"/Name"}' $O/pins/clear
```

A pin is a stand-in, not something the machine did, and the run's status lists it. A replay holds what the capture held,
so a client's write is refused and changes nothing; `--replay-writes=pin` turns a client's `PATCH` into a pin
([serve.md](serve.md#replay-a-sanitized-capture)).

### Make a controller report state out of step

A BMC may answer a write with success and then not apply it, or apply it only at the next reset. A machine whose
controller set has the `desync` capability models that. The `boot` platform has none, so stop the node and start one of
a platform that has it, which serves IPMI over LAN too. `R`, `O` and `AUTH` stay as they are:

```
$ tyto serve --roost testing/roost --platform desync --accounts accounts --addr 127.0.0.1:8443 --admin-addr 127.0.0.1:9443 \
      --ipmi-addr 127.0.0.1:8623
redfish 127.0.0.1:8443
admin 127.0.0.1:9443
ipmi 127.0.0.1:8623
```

Arm it for one attempt, and the tool's next write of that effect is answered as done while the machine keeps its old state:

```
$ curl -s -H "$AUTH" -d '{"controller": "bmc", "effect": "boot-order"}' $O/desync/arm
{"id":1}
```

`GET status` then lists what the controller holds apart from the machine. A scenario that arms desync names
`needs: [desync]`, so it runs only on machines that can. Start the node with `--seed` to repeat the draws of a `probability`
pattern. The capability's rules are in [capabilities.md][roost: capabilities.md#desync].

### Make the service hang or crash

A BMC's web service may hang under load or die and come back, while the machine keeps running. A machine whose
controller set has the `surface-life` capability models that. Stop the node again, and start the platform that has it:

```
$ tyto serve --roost testing/roost --platform surface --accounts accounts --addr 127.0.0.1:8443 --admin-addr 127.0.0.1:9443 \
      --ipmi-addr 127.0.0.1:8623
redfish 127.0.0.1:8443
admin 127.0.0.1:9443
ipmi 127.0.0.1:8623
```

`surface-set` puts the Redfish service in a state, and the state ends of itself after a `for`:

```
$ curl -s -H "$AUTH" -d '{"controller": "bmc", "surface": "redfish", "state": "crashed", "for": "1m"}' $O/surface/set
```

A crashed service refuses connections until its `for` and then its `restart` are over, and has ended every session, so
the tool must log in again: a token from before answers 401. The state `restarting` is a clean restart, which keeps the
sessions. A stuck one takes the connection and answers nothing, so set a timeout on the tool. A stale one answers from a
copy of what it held when it went stale. The set's own `triggers` do the same unasked: the test roost's `surface`
machine hangs the service for a minute when a client makes more than forty requests in a second. `GET status` lists each
surface's state and what began it. Where the set gives `ipmi` a life too, `"surface": "ipmi"` does all this to IPMI over
LAN, and neither touches the other; but a clean restart ends the sessions of IPMI too.
[ipmi.md](ipmi.md#a-service-that-hangs-crashes-or-goes-stale) has what a client sees. A tool can recover a stuck Redfish
service by a Cold Reset over IPMI, unless a load of the controller left both stuck. A scenario names `needs:
[surface-life]`; `surface-crash.yaml` and `surface-load.yaml` of the test roost are worked examples. The capability's
rules are in [capabilities.md][roost: capabilities.md#surface-life].

Boot flags that a tool sets over IPMI stay valid until a boot takes them. Some controllers clear them 60 seconds later. To
see what a tool does there that is late with its reset, have the family say so and advance the clock past them before the
tool resets the machine. See [where boot flags expire](ipmi.md#where-boot-flags-expire).

A controller whose set has the `load` capability climbs a ladder as the tool presses it: slower answers, then refusals
at 503, or 429 with `Retry-After`, then connections taken and left silent, then a last state that recovers by itself or
stays stuck until a reset or an AC cycle. It steps back down as the load falls.
[operator.md](operator.md#controller-load) says how each step is reached and ended.

## 6. Read what the run is worth

A node that invents an answer without saying so would mislead the test, so read `GET status` before you trust a result,
and again after the run: [serve.md](serve.md#read-the-runs-validity) says what each member of its `runValidity` holds.
A result from a run with `provisional` values that bear on what the tool did, or with `unvalidated` controllers, means
less than it appears to.

## 7. Start each test from the same state

A modelled node saves and restores its state, which is how tests share one node without leaking into each other:

```
$ curl -s -H "$AUTH" $O/snapshot -o snap.json
  ... a test that acts, faults and pins ...
$ curl -s -o /dev/null -w '%{http_code}\n' -H "$AUTH" --data-binary @snap.json $O/restore
204
```

A restore puts the machine and the controllers back and drops every pin. Clear faults with `protocol/faults/clear`. For a
test in a script, judge it by exit code, and stop the node by the process id you started:

```
set -euo pipefail
R=https://127.0.0.1:8443 O=http://127.0.0.1:9443/admin/v1 AUTH="Authorization: Bearer $TYTO_ADMIN_TOKEN"
tyto serve --roost testing/roost --platform boot --accounts accounts --addr 127.0.0.1:8443 --admin-addr 127.0.0.1:9443 &
node=$!
trap 'kill -INT "$node"; wait "$node"' EXIT
for _ in $(seq 50); do curl -sf -H "$AUTH" $O/status >/dev/null && break; sleep 0.2; done
curl -sf -H "$AUTH" $O/status >/dev/null
curl -sk -u admin:example-password-1 -f $R/redfish/v1/Systems/1 >/dev/null
```

## Make the test repeatable

The same acts, faults and checks can be written as a scenario, which tyto runs on every machine of a roost that can: an
operator step takes an act by its name, and a request step checks the answer. See [scenarios.md](scenarios.md), and
[run-scenarios.md](run-scenarios.md) to run them. A scenario can also run a tool of your own against the node, as a
`client` step.

## Firmware updates

A controller with the `firmware-update` capability takes an image pushed to its update service, or fetched by a
SimpleUpdate, and the test chooses the outcome: `update-expect` names the versions an image sets, and `update-refuse`
arms a refusal in one of the family's forms, for a count of updates or a window. `update-stall` holds an update in one
of its phases until it is cleared, as an update that hangs. See [operator.md](operator.md#firmware-updates). With them
sit a fault's `window`, the `machine-firmware` act, which stages a version, and a scenario's `schedule`, which holds acts
for the node to make on its clock (see [scenarios.md](scenarios.md#schedule)).

## The host, its settings and the rest of the controller

`machine-host-fault` makes a host hang in its POST, leave its staged settings unread, ignore a boot override once, or
find no device to boot, and `controller-apply-fails` fails the next apply of staged settings with a message the set
states. `attestation-arm` puts a symptom on an attested part: measurements unlike the reference, a missing
certificate, or the recovery image. A controller with an event log appends as the machine's events happen, and one with
an event service pushes each entry to the destinations the tool subscribes and writes it to the event stream. Each is
in [operator.md](operator.md), and its roost data in [capabilities.md][roost: capabilities.md].

[roost: capabilities.md]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md
[roost: capabilities.md#desync]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md#desync
[roost: capabilities.md#surface-life]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md#surface-life
[roost: first-roost.md]: https://github.com/sineferro/roost/blob/main/docs/guides/first-roost.md
