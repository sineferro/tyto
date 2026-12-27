---
name: add-capability
description: >-
  Use when characterizing a machine found something a roost cannot state: a `# needs capability:` line of
  `roost gaps --propose`, or a report of behaviour that captured data cannot say. Adds it as a generic capability.
---

# Add a capability

Follow `docs/guides/add-a-capability.md`. It is the procedure; this skill is the checklist an agent works through.

## Rules that bind

- Name the capability for what it does, never for a vendor, product or firmware. Differences between machines are
  parameters with plain-Redfish defaults; never branch on a vendor.
- Tests first, each behaviour with a positive and a negative test; nothing passes on zero values.
- A parameter check bounds every value and refuses in fixed words that quote nothing of the file.
- Prove it on an artificial machine in `testing/roost/`, whose values are all synthetic. Never copy a real unit's
  capture, names, serials or paths into tyto.
- Comments state contracts or say why; the doc comment of the parameter type is the capability's public description.
- Plain ASCII, lines of at most 130 columns, no outside references in code, docs or messages.

## Read the gap first

What reaches you is a fragment that `roost gaps --propose` printed, or a person's account of what the machine does.

- In a fragment, `# needs capability:` names what is missing, `# proposed:` the class of the gap and how many answers or states
  show it, `# file:` and `# at:` where the roost would state it, and `# judgement:` what the captures disagree on.
- Ask for what the fragment does not say and the behaviour depends on: which requests show it, what the answers are, what a
  plain Redfish service does instead. Do not go to the roost's captures for it.
- Take the behaviour from it and nothing else. The names, paths and values in it are of a real machine and its site, and stay
  out of both repositories.
- See that nothing covers it already: roost's `docs/reference/capabilities.md` and `docs/reference/roost.md`. A new parameter
  of a capability that is there is better than a second one beside it.
- Decide where it goes. A `# file:` under `families/` is a form of the controller's protocol: a key of roost's
  `platform/profile`, and what answers by it in `controller` here, in place of steps 1 to 3.
  Anything else is a set's capability: all the steps.

## Checklist

Steps 1, 2, 5 and 6 are in the roost repository (`github.com/sineferro/roost`); the others are in tyto, on a roost that has
them.

1. `platform/capabilities.go`: parameter type with a doc comment and a bounding `check() error`; pointer field on
   `Capabilities` tagged with the name.
2. `platform/capabilities_test.go` (`TestCapabilityParameters`): loads and refusals. Seed
   `FuzzCapabilities` from them and fuzz it: `go test -run '^$' -fuzz '^FuzzCapabilities$' -fuzztime 30s ./platform`.
3. `controller/capability/capability.go`: a builder in `builders`. Tests beside `TestReset`; add the name to the
   package comment's list.
4. `testing/roost/`: a machine, a platform tree whose set switches it on and names the machine in `captures`, and a
   scenario that `needs` it, named by a case line (`NAME T-X-NNN: scenario`) of a gates file CI runs, or
   `go test ./internal/dev/gatecheck` fails. `go run . roost check testing/roost`, then `make scenarios`.
5. Closed word lists: `schemaLayout` in `platform/schema_test.go` and `capabilityWords` in
   `platform/capabilities_reference_test.go`.
6. Regenerate and read the diffs:
   - `go test -tags testhooks ./format/{machinefile,roostdir,scenariofile,toolfile} ./platform ./platform/profile
      -run '^TestRoostSchema$' -update`
   - `go test ./platform -run '^TestCapabilityReference$' -update`
   Then run each again without `-update`; they must pass.
7. Where the gap came as a `# needs capability:` line, teach the proposer in roost's `characterize/` (the `propose_*.go` of
   that gap class) to emit the YAML that states it in place of that line, with a test beside it; then
   `go test -tags testhooks ./characterize/...` there and `./internal/command/e2e` here.
8. Gate cases take the next free number in their suite's `testing/gates/` file; run `go test ./internal/dev/gatecheck`.
9. Verify by exit code: gofmt, `go vet` in both tag sets, `make lint spdx`, and tagged and untagged tests of
   `./platform/... ./format/... ./start/... ./characterize/...` in roost, of
   `./controller/capability ./node ./internal/command/e2e` in tyto, and of every package that imports a changed one.
10. Report back what the roost states now: the key or the capability's name with its parameters, and the releases of roost and
    tyto that have it. Whoever characterizes the machine runs `roost gaps --propose` again: the line is gone.
