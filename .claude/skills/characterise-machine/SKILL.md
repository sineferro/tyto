---
name: characterise-machine
description: Use when taking a machine from captures of its BMC, or from its BMC's firmware image, into a roost that serves it.
---

# Characterise a machine

`docs/guides/characterize.md` walks the whole loop once on a stand-in unit. roost has the rest:
`docs/guides/author.md` (https://github.com/sineferro/roost/blob/main/docs/guides/author.md) says what scaffold and gaps write
and what each gap class means, and `docs/reference/roost.md`
(https://github.com/sineferro/roost/blob/main/docs/reference/roost.md) has every key. Placeholders: `<roost>`,
`<capture>` (a name under `<roost>/captures/sanitized/`), `<tree>`, `<machine>`, `<label>`.

Code proposes; you drive the loop and make the judgement calls. Run every command but `tyto capture` with the `TYTO_`
variables unset. Read the `capture-safely` skill before any run against a real BMC.

## The loop

1. **Capture each unit, sanitized into the roost,** by the `capture-safely` skill (`tyto roost init <roost>` once).
   Give every capture of a site the same `--key`, so pseudonyms agree across captures. Record the unit and the states it
   was in with `--unit` and `--state`, or afterwards with `tyto capture tag --in <roost>/captures/sanitized/<capture>`.
2. **Measure the vendor's delta against the baseline.** Read the family as the generic `dmtf` one, and propose:

   ```
   tyto capture tag --in <roost>/captures/sanitized/<capture> --family dmtf
   tyto roost gaps --roost <roost> --propose > <scratch>/proposals.yaml   # exit 1 while it proposes anything
   ```

   The first fragment creates `families/<capture>.yaml` on `baseline: dmtf`; its `# then:` line retags the capture to
   it (its path is relative to the roost). Put each fragment in its `# file:` at its `# at:` (a list there is appended
   to), at its `# replaces:`, or as a new file where it says `# create`. Then run `tyto roost check` and propose again, until
   only judgements are left. Only the first capture of a family is tagged `dmtf`: take later ones with
   `--family <the family made>`, or tag them so, and gaps measures them against it. Settle the family's fingerprint
   and image key before step 3: scaffold keys each set by the level the family's key reads, and never writes into a
   tree that exists.
3. **Scaffold the tree and the machine,** then propose again for what the tree binds (quantities, states, levels):

   ```
   tyto roost scaffold --roost <roost> --capture <capture> --platform <tree> --machine <machine>
   ```

4. **Make the judgement calls.** Each `# judgement:` line is yours. Sort what the captures show:
   - what every unit at every level agrees on goes in the family;
   - what differs by firmware level goes in a set per controller and level, `controllers/<controller>/<level>.yaml`,
     and the bundles that combine them (test roost trees `levels` and `uplevels`);
   - what differs by unit is unit data: tag each capture `--unit <label>` and give its set entry that `unit`.
   A set may list several captures; the first is the primary, which compare holds the set to, and gaps reads the
   family's forms over every capture of the family. Each `# needs capability:` names what the roost cannot state yet:
   take it to the `add-capability` skill. Neither aid writes anything of IPMI over LAN, a surface a Redfish capture
   does not show: state it by hand, as `docs/guides/ipmi.md#state-it-for-a-platform` says.
5. **Check** after every edit: `tyto roost check <roost>` exits 0, or 4 with the file and the refusal.
6. **Serve it and read its status:**

   ```
   token=<at least 16 bytes>
   TYTO_ADMIN_TOKEN=$token tyto serve --roost <roost> --platform <tree> --accounts <file> \
       --addr 127.0.0.1:18443 --admin-addr 127.0.0.1:18444 &
   # once it prints "admin 127.0.0.1:18444":
   curl -s -H "Authorization: Bearer $token" http://127.0.0.1:18444/admin/v1/status
   ```

   `runValidity` lists what the node cannot stand behind, stand-ins as `provisional` (in
   roost's `docs/reference/glossary.md`).
   Stop the server by its PID.
7. **Compare served with captured:** `tyto roost compare <roost>` prints `same` for each set and exits 0; 10 lists each
   difference by path and class (`tyto roost compare --help`).
8. **Run the scenarios and the roost's gates file,** from a tyto checkout:

   ```
   make scenarios ROOST=<roost>
   make gate ROOST=<roost> GATES=<the roost's gates file>    # case lines: NAME T-X-NNN: scenario [scenario...]
   ```

9. **With the firmware image,** follow `docs/guides/emulate.md`: ask the image what it wants with
   `tyto fw probe --emulator <qemu-system-arm> --machine <board> --image <image> --out <scratch dir>`, start
   `platforms/<tree>/emulation/bmc.yaml` from the file it prints, check the roost, then serve the tree with
   `--emulate bmc --image bmc=<image> --vm <file>`. Public images only.
10. **Record what is left** in the roost beside the machine: each `runValidity` row, each `provisional` source, each
    judgement and why you made it. Then go round again with the next capture.

## Done when

`tyto roost check`, `tyto roost compare`, `make scenarios ROOST=<roost>` and `make gate ROOST=<roost> GATES=<file>` exit 0, and
`tyto roost gaps --propose` proposes nothing that is not a recorded judgement or a capability taken to `add-capability`.

## Rules that bind

- Captures, identity maps and keys stay in the roost and on this machine: never in tyto, never committed, never
  uploaded. Read `CLAUDE.md`'s raw-data rules before touching `captures/`.
- Nothing in tyto names the machine, its vendor, its serials or its site. The roost holds that.
