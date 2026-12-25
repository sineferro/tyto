# The data path

Real data goes in at one end and a simulated node comes out of the other. The first half, from a BMC to a sanitized capture
in a roost, is roost's: [its data path][roost: data-path.md] says how a capture and a trace are taken, what raw means, how the
`UNSANITIZED` marker comes off, and how the sanitizer works. The second half, from the roost to a node, is this page's.

```
real BMC --capture--> raw capture --sanitize--> sanitized capture --> roost --> serve
         \____________________ roost ____________________________/          \-> tyto roost check, scenarios, compare
```

`tyto capture` and `tyto record` run roost's tools, and write the same outputs with the same markers.

## The marker

Raw output holds real names, addresses, serials and secrets, and an `UNSANITIZED` file in its directory says so. Serve
refuses a capture that carries a marker, in its directory, in one below it or in any above it, with exit 4. It does not
check `--roost`, `--accounts` or `--config` files for markers.

## Serve

`tyto serve --replay DIR` picks the family a capture is served on in one order everywhere: the family named explicitly
(`--family`), else the one the capture recorded, else it refuses. With `--platform` the capture is modelled on a
platform tree of the roost, and must be the one the tree's exposing set is keyed by. `--platform` alone serves the
capture that set references, a roost machine's or a sanitized capture of the roost, on the family it records. The
run's validity listing names the family and whether tyto or the roost defined it. It does not say whether the flag or
the capture chose it.

`tyto roost check` starts each platform tree of the roost at each bundle on its exposing set's primary capture, and
each bundle and switches a scenario starts a machine on, as serve starts a node, so what serve would refuse at those
starts fails the check. Of the captures it reads only the sanitized ones a set lists, and lists one the checkout does
not hold without refusing it: serve can still refuse a capture the check did not read, or one it listed.

A set lists one to sixteen captures, the first the primary, each a roost machine, with the switches it turns on, or a
sanitized capture of the roost, `captures/sanitized/<name>`, and may tag it with the host's power, named states and a
unit. Serve imports only the capture it serves, the primary unless a start names another the set lists; the check admits
each capture listed. A capture may declare the answers in that capture that strict JSON refuses, which are served as
captured and read for nothing else; see [the roost
reference][roost: roost.md#controller-sets-controllerscontrollerlevelyaml].

[roost: data-path.md]: https://github.com/sineferro/roost/blob/main/docs/data-path.md
[roost: roost.md#controller-sets-controllerscontrollerlevelyaml]: https://github.com/sineferro/roost/blob/main/docs/reference/roost.md#controller-sets-controllerscontrollerlevelyaml
