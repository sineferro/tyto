# Add a capability

A capability is a generic behaviour a controller set switches on by name and parameterises in its set's `capabilities`.
Add one when a machine does something its captured data cannot say, and no capability in
[capabilities.md][roost: capabilities.md] covers it.

Its name and parameters are part of the roost format, so they are declared in
[roost](https://github.com/sineferro/roost). What it does is tyto's. Section 1 and the first half of section 4 are a
change to roost; the rest is a change to tyto, made on a roost that has the first. While you work on both, join the two
checkouts in a Go workspace outside both.

## Before you start

- **Name it for what it does**, never for a vendor, product or firmware: `mirrored-boot-order`, not the name of the BMC
  that first showed it. The name is a lower-case word or words joined by `-`.
- **Make the difference data.** What differs between machines goes in the parameters, with defaults that suit a plain
  Redfish service. tyto's core never branches on a vendor.
- **Check the closed lists.** A capability name is also a word a scenario `needs`, so it must not clash with a feature:
  `relay`, `relays`, `ports`, `sensors`, `metric-report`, `host-off`, `divergences`.
- **Write the tests first.** Every behaviour has a positive and a negative test, and no test passes on zero values.

## 1. Declare it in the registry

The registry is the `Capabilities` struct in roost's `platform/capabilities.go`. The paths of this section are roost's.
Every field is an exported pointer to a type that checks its own parameters, and its `yaml` tag is the capability's
name. The rest of tyto learns the name from the tag: `CapabilityNames`, the scenario `needs` words, the builders test
and the generated reference.

1. Add a parameter type with a doc comment that says what the capability does. The comment becomes its entry in
   `capabilities.md`, with each field name it mentions written as its key; the reference test refuses a capability
   with no comment.
2. Give it a `check() error` that bounds every value: at most `maxCapEntries` entries in a list or map, at most
   `maxCapValue` bytes in a value, paths through `atPath`, pointers through `atPointer`, and a closed list for every
   switch. A refusal uses fixed words and never quotes the file.
3. Add the field to `Capabilities`. `TestWalkCapabilities` and the package's start refuse a field that is not an
   exported pointer to a type with `check`, or that repeats a name.

A capability with no parameters is an empty struct whose `check` returns nil, as `BootOrder` is.

Test the parameters in `platform/capabilities_test.go` (`TestCapabilityParameters`): each form that loads and each one
that is refused. Add seeds to `FuzzCapabilities` in `platform/capabilities_fuzz_test.go` from those cases, and run it:

```
go test -tags testhooks -run '^$' -fuzz '^FuzzCapabilities$' -fuzztime 30s ./platform
```

## 2. Build its behaviour

The behaviour lives in `controller/capability`. Add a builder to the `builders` map in `capability.go`, keyed by the
capability's name; `TestBuilders` fails until every name has one. The builder reads what it needs from the capture
through the building context and adds a part to the set: the places it claims, the classes of the properties it
writes, and what it shows at a path. Two capabilities that claim one place are refused.

Test it in `controller/capability` against a synthetic capture, in the style of `TestReset` and `TestStoredSettings`:
what it does when switched on, and that nothing changes when it is not named.

## 3. Prove it on an artificial machine

A capability is proved on a machine in the test roost, `testing/roost/`, whose values are all synthetic:

1. a machine in `testing/roost/machines/` whose resources the capability acts on;
2. a platform tree in `testing/roost/platforms/` whose set switches the capability on, and names the machine in its
   `captures` list;
3. a scenario in `testing/roost/scenarios/` that `needs` the capability and drives it as a client would, and a case
   line that names it, `NAME T-X-NNN: scenario`, in one of the gates files CI runs (`tools.txt`, `replay.txt`,
   `model.txt`, `telemetry.txt`, `ipmi.txt`, `host.txt` or `emulated.txt`): a scenario of the test roost that no such
   line names fails `go test ./internal/dev/gatecheck`.

Most files there are a copy of roost's, and `go test ./testing/local` fails where one differs. Add new files rather than change
those, and name them in the list of `testing/local/local_test.go`.

[first-roost.md][roost: first-roost.md] walks through the shapes of these files. Check the roost, then run its scenarios:

```
go run . roost check testing/roost
make scenarios
```

## 4. Regenerate the references

The schema goldens and the capability reference follow the registry. Both are in roost. Rewrite them there, then read the
diff:

```
go test -tags testhooks ./format/{machinefile,roostdir,scenariofile,toolfile} ./platform ./platform/profile \
    -run '^TestRoostSchema$' -update
go test ./platform -run '^TestCapabilityReference$' -update
```

If a parameter takes a closed list of words, add it to the `Words` of `schemaLayout` in `platform/schema_test.go` and
to `capabilityWords` in `platform/capabilities_reference_test.go`, so that the golden and the reference list them. A
parameter of a kind the reference cannot name (a map not keyed by text, say) fails `TestCapabilityReference`.

The roost reference needs no edit for a capability's parameters: `TestSchemaReference`, in roost's
`format/roostdir`, reads them from the generated `capabilities.md`.

## 5. Gate it and verify

A new gate case takes the next free number in its suite's file under `testing/gates/`. After changing a gates file,
run `go test ./internal/dev/gatecheck`.

Then run the checks in each repository, judged by exit code, over the changed packages and every package that imports one:

```
test -z "$(gofmt -l .)"
go vet ./... && go vet -tags testhooks ./...
make lint spdx
PKGS='./controller/capability ./node'     # in roost: PKGS='./platform ./format/... ./start/... ./characterize/...'
go test -tags testhooks $PKGS && go test $PKGS
```

[roost: capabilities.md]: https://github.com/sineferro/roost/blob/main/docs/reference/capabilities.md
[roost: first-roost.md]: https://github.com/sineferro/roost/blob/main/docs/guides/first-roost.md
