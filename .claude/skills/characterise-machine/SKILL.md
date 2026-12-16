---
name: characterise-machine
description: Use when taking a machine from a capture of its BMC into a roost that serves it.
---

# Characterise a machine (sketch)

A sketch: the order and the checks are settled, the authoring aids are not yet written. Every key is in
`docs/reference/roost.md`; the shapes are in `docs/guides/first-roost.md` and the test roost, `testing/roost/`.
Examples below use placeholders: `<roost>`, `<label>`, `<capture>` (the directory name a capture run prints),
`<family>`, `<tree>`.

## The loop

1. **Capture, sanitized into the roost.** Follow the `capture-safely` skill and `docs/guides/capture.md`:

   ```
   tyto roost init <roost>            # once
   TYTO_USER=<user> TYTO_PASSWORD=<password> \
       tyto capture --target https://<bmc> --tls-fingerprint <sha256> --label <label> --roost <roost> --key <keyfile>
   ```

   Use the same key for every capture of a site, so pseudonyms stay stable across captures.
2. **Verify and read the report.** Read `<roost>/captures/sanitized/<capture>.sanitize-report.json`, then:

   ```
   tyto capture verify --in <roost>/captures/sanitized/<capture> --roost <roost>
   ```

   Exit 0 only. A finding is fixed with a roost sanitizer rule file and a fresh sanitize, never a waiver you have
   not checked.
3. **Write the roost data.** In this order, copying shapes from the closest test-roost machine (`boot` for one BMC,
   `relay` for a BMC relaying a second controller, `levels` for firmware levels across bundles):
   - the family, `families/<family>.yaml`: baseline, protocol profile rows per image line, channel and version;
   - the platform tree, `platforms/<tree>/`: `topology.yaml`, `hardware.yaml`, `bundles/`, and per controller
     and level a set, one file `controllers/<controller>/<level>.yaml` holding its key (where its family reads one)
     and the capture reference, its `capabilities` and its `stated` rows;
   - the machine, `machines/<name>.yaml`, naming the family and platform.
   Then let `tyto roost gaps --roost <roost> --propose` print the mechanical rest: put each fragment where its
   comments say, settle each `# judgement:`, and take each `# needs capability:` to step 7.
4. **Check the roost** after each file: `tyto roost check <roost>`. Exit 4 names the file and the refusal.
5. **Serve it** and read its status. With `--platform` alone the tree serves its own capture reference; on the test
   roost, from a tyto checkout:

   ```
   export TYTO_ADMIN_TOKEN=<at least 16 bytes>
   tyto serve --roost testing/roost --platform boot --addr 127.0.0.1:18443 --admin-addr 127.0.0.1:19443 &
   # wait until serve prints "admin 127.0.0.1:19443", then:
   curl -s -H "Authorization: Bearer $TYTO_ADMIN_TOKEN" http://127.0.0.1:19443/admin/v1/status
   ```

   For your machine: `--roost <roost> --platform <tree>`, adding `--replay <roost>/captures/sanitized/<capture>` and
   `--family <family>` to model another capture. `runValidity` lists what the node cannot stand behind:
   `unvalidated` images, `unmodelledWrite`, `uncalibrated`, `divergences`, `warnings`, and `source` rows whose `from`
   is `provisional` (no capture or manual stands behind the value; see `docs/reference/glossary.md`). Drive the node
   with a client, then read it again. Stop the server by its PID.
6. **Run the scenarios,** from a tyto checkout:

   ```
   make scenarios ROOST=<roost>
   make gate ROOST=<roost> GATES=<the roost's gates file>
   ```

7. **When tyto lacks a behaviour,** add a generic capability with the `add-capability` skill, proved on an
   artificial machine in `testing/roost/`. Never write machine-specific code or data into tyto.
8. **Record what the capture shows that the family does not:** each `runValidity` row left, each `provisional`
   source, and each stated row you had to write. Keep that list in the roost beside the machine.

## Done when

- `tyto roost check <roost>` exits 0;
- `make scenarios ROOST=<roost>` exits 0, and so does `make gate ROOST=<roost> GATES=<the roost's gates file>`, whose
  summary shows no failed case.

## Rules that bind

- Captures, identity maps and keys stay in the roost and on this machine: never in tyto, never committed, never
  uploaded. Read `CLAUDE.md`'s raw-data rules before touching `captures/`.
- Nothing in tyto names the machine, its vendor, its serials or its site. The roost holds that.
