// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/machine"
)

var (
	boxTarget   = statekey.Region("host", statekey.BootTarget)
	boxEnabled  = statekey.Region("host", statekey.BootEnabled)
	boxMode     = statekey.Region("host", statekey.BootMode)
	boxNext     = statekey.Region("host", statekey.BootNext)
	boxOrder    = statekey.Region("host", statekey.BootEntries)
	boxConsumed = statekey.Region("host", statekey.BootConsumed)
	boxUsedNext = statekey.Region("host", statekey.BootConsumedNext)
)

const allowableTargets = "/Boot/BootSourceOverrideTarget@Redfish.AllowableValues"

func override(enabled, mode, target string) string {
	return `{"Boot":{"BootSourceOverrideEnabled":"` + enabled + `","BootSourceOverrideMode":"` + mode +
		`","BootSourceOverrideTarget":"` + target + `"}}`
}

func quoted(s string) string { b, _ := json.Marshal(s); return string(b) }

func list(es ...string) string { b, _ := json.Marshal(es); return string(b) }

// withContinuous lets the boot override take a Continuous enablement.
func withContinuous(c *platform.Capabilities) {
	if c.BootOverride != nil {
		c.BootOverride.Enablements = []string{"Disabled", "Once", "Continuous"}
	}
}

// targetsOf are the override targets the machine file lists but for None and the one that names the next boot option.
func targetsOf(t *testing.T, m *machines.M) []string {
	t.Helper()
	var out []string
	for _, v := range m.DeclaredList(t, m.System(), allowableTargets) {
		if v != "None" && v != "UefiBootNext" {
			out = append(out, v)
		}
	}
	if len(out) < 2 {
		t.Fatalf("machine %s lists %v as override targets, want two beside None and UefiBootNext", m.Name, out)
	}
	return out
}

func TestBootOverride(t *testing.T) {
	needs := []string{"boot-override", "boot-order"}
	t.Run("T-MODEL-201", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			sys := m.System()
			for _, target := range targetsOf(t, m) {
				b := bmcOf(t, m, func(c *platform.Capabilities) { c.BootOverride.TargetAfterOnce = "none" })
				b.wantDone("PATCH Once "+target, b.write("PATCH", sys, override("Once", "UEFI", target)))
				b.wantAt(target, sys, "/Boot/BootSourceOverrideEnabled", `"Once"`, "/Boot/BootSourceOverrideTarget",
					quoted(target))
				if got := b.mailbox(boxTarget); got != target {
					t.Errorf("%s: the boot request holds %q", target, got)
				}
				b.power(machine.On)
				b.clk.Advance(powerOn + 4*time.Second)
				b.wantAt(target+" before boot complete", sys, "/Boot/BootSourceOverrideEnabled", `"Once"`)
				b.clk.Advance(time.Hour)
				b.wantAt(target+" after boot complete", sys, "/Boot/BootSourceOverrideEnabled", `"Disabled"`,
					"/Boot/BootSourceOverrideTarget", `"None"`)
				if got := b.mailbox(boxConsumed); got != target {
					t.Errorf("%s: boot complete consumed %q", target, got)
				}
			}
		})
	})
	t.Run("a kept target outlasts the boot that took it, and a write of Once alone arms it again", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			sys, target := m.System(), targetsOf(t, m)[0]
			b := bmcOf(t, m, func(c *platform.Capabilities) { c.BootOverride.TargetAfterOnce = "keep" })
			b.wantDone("PATCH Once", b.write("PATCH", sys, override("Once", "UEFI", target)))
			b.boot()
			b.wantAt("after the boot", sys, "/Boot/BootSourceOverrideEnabled", `"Disabled"`,
				"/Boot/BootSourceOverrideTarget", quoted(target))
			b.wantDone("PATCH Once alone", b.write("PATCH", sys, `{"Boot":{"BootSourceOverrideEnabled":"Once"}}`))
			b.wantAt("after Once alone", sys, "/Boot/BootSourceOverrideEnabled", `"Once"`,
				"/Boot/BootSourceOverrideTarget", quoted(target))
			if got := b.mailbox(boxTarget); got != target {
				t.Errorf("the boot request holds %q, want the kept target %q", got, target)
			}
		})
	})
	t.Run("a Continuous override persists across boots; a Disabled one holds its target and no boot takes it",
		func(t *testing.T) {
			machines.Each(t, needs, func(t *testing.T, m *machines.M) {
				sys, targets := m.System(), targetsOf(t, m)
				next := m.DeclaredList(t, sys, "/Boot/BootOrder")[1]
				b := bmcOf(t, m, withContinuous)
				b.wantDone("PATCH Continuous", b.write("PATCH", sys, override("Continuous", "UEFI", targets[1])))
				b.boot()
				b.boot()
				b.wantAt("after two boots", sys, "/Boot/BootSourceOverrideEnabled", `"Continuous"`,
					"/Boot/BootSourceOverrideTarget", quoted(targets[1]))
				b.wantDone("PATCH Disabled", b.write("PATCH", sys, override("Disabled", "UEFI", "None")))
				b.wantAt("after Disabled", sys, "/Boot/BootSourceOverrideEnabled", `"Disabled"`,
					"/Boot/BootSourceOverrideTarget", `"None"`)
				b.wantDone("PATCH a target alone while Disabled", b.write("PATCH", sys,
					`{"Boot":{"BootSourceOverrideTarget":"`+targets[0]+`"}}`))
				b.wantAt("after the target alone", sys, "/Boot/BootSourceOverrideTarget", quoted(targets[0]),
					"/Boot/BootSourceOverrideEnabled", `"Disabled"`)
				consumed := b.mailbox(boxConsumed)
				b.boot()
				if got := b.mailbox(boxConsumed); got != consumed || b.mailbox(boxTarget) != targets[0] {
					t.Errorf("a boot took the Disabled request: consumed %q, request %q", got, b.mailbox(boxTarget))
				}
				b.wantDone("a next boot while Disabled", b.write("PATCH", sys, `{"Boot":{"BootNext":"`+next+`"}}`))
				b.wantAt("a next boot held while Disabled", sys, "/Boot/BootNext", quoted(next),
					"/Boot/BootSourceOverrideEnabled", `"Disabled"`)
				b.boot()
				if got := b.mailbox(boxNext); got != next {
					t.Errorf("a boot took the Disabled request's next boot: %q", got)
				}
			})
		})
	t.Run("an enablement or a mode the family does not take is refused, the override unchanged", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			sys, target := m.System(), targetsOf(t, m)[0]
			b := bmcOf(t, m)
			b.wantDone("PATCH Once", b.write("PATCH", sys, override("Once", "UEFI", target)))
			cases := map[string]struct {
				body string
				form profile.Value[profile.Refusal]
			}{
				"enablement Sometimes": {override("Sometimes", "UEFI", target), b.errs.NotInList},
				"mode Bogus":           {override("Once", "Bogus", target), b.errs.NotInList},
				"mode as a number":     {`{"Boot":{"BootSourceOverrideMode":1}}`, b.errs.TypeError},
			}
			enablements := b.caps.BootOverride.Enablements
			if len(enablements) == 0 {
				enablements = dmtfEnablements
			}
			if !slices.Contains(enablements, "Continuous") {
				cases["an enablement the capability does not list"] = struct {
					body string
					form profile.Value[profile.Refusal]
				}{override("Continuous", "UEFI", target), b.errs.NotInList}
			}
			for what, c := range cases {
				b.wantRefused(what, b.write("PATCH", sys, c.body), c.form)
			}
			b.wantAt("after the refusals", sys, "/Boot/BootSourceOverrideTarget", quoted(target),
				"/Boot/BootSourceOverrideMode", `"UEFI"`)
			if got := b.mailbox(boxMode); got != "UEFI" {
				t.Errorf("the request's mode is %q, want UEFI", got)
			}
		})
	})
	t.Run("a ReadOnly account's override is refused as the privilege map says, an Operator's taken", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			sys, target := m.System(), targetsOf(t, m)[0]
			b := bmcOf(t, m)
			a := b.send("PATCH", sys, override("Once", "UEFI", target), reader)
			if a.Status != b.forbidden {
				t.Errorf("a ReadOnly PATCH = %d %q, want the forbidden form's %d", a.Status, a.Body, b.forbidden)
			}
			b.wantAt("after the ReadOnly PATCH", sys, "/Boot/BootSourceOverrideEnabled", `"Disabled"`)
			b.wantDone("an Operator's PATCH", b.send("PATCH", sys, override("Once", "UEFI", target), oper))
			b.wantAt("after the Operator's PATCH", sys, "/Boot/BootSourceOverrideTarget", quoted(target))
		})
	})
}

// walkModes sets each mode in turn and back to the first, through a boot and an override each consumes, and holds the
// mode and the one list of targets throughout.
func walkModes(t *testing.T, b *bmc, modes []string) {
	t.Helper()
	sys, target := b.system, targetsOf(t, b.mach)[0]
	targets := b.mach.Declared(t, sys, allowableTargets)
	for _, mode := range append(slices.Clone(modes), modes[0]) {
		b.wantDone("PATCH mode "+mode, b.write("PATCH", sys, `{"Boot":{"BootSourceOverrideMode":"`+mode+`"}}`))
		b.wantAt("mode "+mode, sys, "/Boot/BootSourceOverrideMode", quoted(mode))
		b.boot()
		b.wantAt("mode "+mode+" after a boot", sys, "/Boot/BootSourceOverrideMode", quoted(mode))
		b.wantAt("mode "+mode, sys, allowableTargets, targets)
		b.wantDone("PATCH a target in mode "+mode, b.write("PATCH", sys,
			`{"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"`+target+`"}}`))
		b.wantAt("a target written alone in mode "+mode, sys, "/Boot/BootSourceOverrideMode", quoted(mode))
		b.boot()
		b.wantAt("mode "+mode+" after its override is consumed", sys, "/Boot/BootSourceOverrideMode", quoted(mode))
	}
}

// dmtfModes are the boot modes the DMTF names, which a boot override takes where its parameters list none.
var dmtfModes = []string{"UEFI", "Legacy"}

// dmtfEnablements are the enablements it takes where they are not listed.
var dmtfEnablements = []string{"Disabled", "Once", "Continuous"}

func TestBootMode(t *testing.T) {
	needs := []string{"boot-override", "boot-order"}
	t.Run("an override whose parameters list none takes the DMTF's modes and enablements", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			b := bmcOf(t, m, func(c *platform.Capabilities) { c.BootOverride.Modes, c.BootOverride.Enablements = nil, nil })
			walkModes(t, b, dmtfModes)
			target := targetsOf(t, m)[0]
			for _, enabled := range dmtfEnablements {
				b.wantDone("PATCH "+enabled, b.write("PATCH", b.system, override(enabled, "UEFI", target)))
			}
			b.wantRefused("a mode the DMTF does not name", b.write("PATCH", b.system,
				`{"Boot":{"BootSourceOverrideMode":"Floppy"}}`), b.errs.NotInList)
			b.wantRefused("an enablement it does not name", b.write("PATCH", b.system,
				override("Sometimes", "UEFI", target)), b.errs.NotInList)
		})
	})
	t.Run("T-MODEL-202", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			b := bmcOf(t, m)
			modes := b.caps.BootOverride.Modes
			if len(modes) == 0 {
				modes = dmtfModes
			}
			walkModes(t, b, modes)
			b.wantRefused("a mode the capability does not list", b.write("PATCH", b.system,
				`{"Boot":{"BootSourceOverrideMode":"Floppy"}}`), b.errs.NotInList)
		})
	})
}

func TestBootNext(t *testing.T) {
	needs := []string{"boot-override", "boot-order"}
	next := func(entry string) string {
		return `{"Boot":{"BootNext":"` + entry + `","BootSourceOverrideEnabled":"Once",` +
			`"BootSourceOverrideTarget":"UefiBootNext"}}`
	}
	t.Run("T-MODEL-203", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			sys := m.System()
			entry := m.DeclaredList(t, sys, "/Boot/BootOrder")[1]
			b := bmcOf(t, m)
			b.wantDone("PATCH BootNext", b.write("PATCH", sys, next(entry)))
			b.wantAt("BootNext set", sys, "/Boot/BootNext", quoted(entry))
			if got := b.mailbox(boxNext); got != entry {
				t.Errorf("the request names %q", got)
			}
			b.boot()
			b.wantAt("after the boot", sys, "/Boot/BootNext", `null`, "/Boot/BootSourceOverrideEnabled", `"Disabled"`)
			if got, used := b.mailbox(boxConsumed), b.mailbox(boxUsedNext); got != "UefiBootNext" || used != entry {
				t.Errorf("boot complete consumed %q, entry %q; want UefiBootNext and %s", got, used, entry)
			}
		})
	})
	t.Run("a BootNext naming no boot option, or not a string, is refused and changes nothing", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			sys := m.System()
			b := bmcOf(t, m)
			b.wantRefused("an unknown entry", b.write("PATCH", sys, next("Boot9999")), b.errs.NotInList)
			b.wantRefused("a number", b.write("PATCH", sys, `{"Boot":{"BootNext":3}}`), b.errs.TypeError)
			b.wantAt("after the refusals", sys, "/Boot/BootNext", `null`, "/Boot/BootSourceOverrideEnabled", `"Disabled"`)
			if got := b.mailbox(boxTarget); got != "" {
				t.Errorf("a refused BootNext left the request %q", got)
			}
		})
	})
}

func TestBootOrder(t *testing.T) {
	needs := []string{"boot-order"}
	order := func(entries ...string) string { return `{"Boot":{"BootOrder":` + list(entries...) + `}}` }
	reversed := func(es []string) []string {
		out := slices.Clone(es)
		slices.Reverse(out)
		return out
	}
	t.Run("T-MODEL-204", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			sys := m.System()
			held := m.DeclaredList(t, sys, "/Boot/BootOrder")
			n := len(held)
			b := bmcOf(t, m)
			want := reversed(held)
			b.wantDone("PATCH a permutation", b.write("PATCH", sys, order(want...)))
			b.wantAt("after the PATCH", sys, "/Boot/BootOrder", list(want...))
			b.boot()
			b.wantAt("after a boot", sys, "/Boot/BootOrder", list(want...))
			for what, bad := range map[string][]string{
				"one left out":     held[1:],
				"one twice":        append(slices.Clone(held[:n-1]), held[0]),
				"one unknown":      append(slices.Clone(held[:n-1]), "Boot9999"),
				"an extra":         append(slices.Clone(held), "Boot9999"),
				"an empty one":     append(slices.Clone(held[:n-1]), ""),
				"nothing at all":   {},
				"a different case": append([]string{strings.ToLower(held[0])}, held[1:]...),
			} {
				b.wantRefused(what, b.write("PATCH", sys, order(bad...)), b.errs.NotInList)
			}
			b.wantRefused("not a list", b.write("PATCH", sys, `{"Boot":{"BootOrder":`+quoted(held[0])+`}}`),
				b.errs.TypeError)
			b.wantAt("after the refusals", sys, "/Boot/BootOrder", list(want...))
			if got := b.mailbox(boxOrder); got != list(want...) {
				t.Errorf("the machine's order is %s, want %s", got, list(want...))
			}
		})
	})
	t.Run("a boot order and an override in one PATCH apply together, in one machine batch", func(t *testing.T) {
		machines.Each(t, []string{"boot-order", "boot-override"}, func(t *testing.T, m *machines.M) {
			sys, target := m.System(), targetsOf(t, m)[0]
			held := m.DeclaredList(t, sys, "/Boot/BootOrder")
			want := reversed(held)
			b := bmcOf(t, m)
			_, _, _ = b.m.Events(0)
			before := b.m.View().Seq()
			b.wantDone("an order and an override", b.write("PATCH", sys, `{"Boot":{"BootOrder":`+list(want...)+
				`,"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"`+target+`"}}`))
			if got, requested := b.mailbox(boxOrder), b.mailbox(boxTarget); got != list(want...) || requested != target {
				t.Errorf("the PATCH left the order %q and the target %q", got, requested)
			}
			batches, _, _ := b.m.Events(before)
			if len(batches) != 1 {
				t.Errorf("the PATCH published %d batches, want one", len(batches))
			}
			b.wantRefused("an order and a bad override", b.write("PATCH", sys,
				`{"Boot":{"BootOrder":`+list(held...)+`,"BootSourceOverrideEnabled":"Never"}}`), b.errs.NotInList)
			if got := b.mailbox(boxOrder); got != list(want...) {
				t.Errorf("a refused PATCH changed the order to %s", got)
			}
		})
	})
}

// mirrored is what a mirrored boot order shows of a machine: the resource, and the entries and mode the machine file
// gives it. An entry names a boot option by its device, the text after the capability's DeviceAfter, found in the
// option's display name; one that names none keeps its place.
type mirrored struct {
	at, pointer, mode string
	entries           []string
	option            map[string]string // the boot option reference of each entry that names one
}

func mirrorOf(t *testing.T, b *bmc) mirrored {
	t.Helper()
	c := b.caps.MirroredBootOrder
	at := strings.ReplaceAll(c.Resource, "{system}", b.system)
	mr := mirrored{at: at, pointer: c.Pointer, mode: c.ModePointer, entries: b.mach.DeclaredList(t, at, c.Pointer),
		option: map[string]string{}}
	type opt struct{ ref, name string }
	var opts []opt // in the order the machine file lists them, which the first match of a device follows
	for i := 0; ; i++ {
		p := b.mach.Path("BootOption", i)
		if p == "" {
			break
		}
		var o opt
		_ = json.Unmarshal([]byte(b.mach.Declared(t, p, "/BootOptionReference")), &o.ref)
		_ = json.Unmarshal([]byte(b.mach.Declared(t, p, "/DisplayName")), &o.name)
		opts = append(opts, o)
	}
	for _, e := range mr.entries {
		_, device, cut := strings.Cut(e, c.DeviceAfter)
		if !cut || device == "" || c.DeviceAfter == "" {
			continue
		}
		for _, o := range opts {
			if strings.Contains(o.name, device) {
				mr.option[e] = o.ref
				break
			}
		}
	}
	if c.DeviceAfter != "" && len(mr.option) == 0 {
		t.Fatalf("machine %s says entries name a device after %q, and none of its %d entries names a boot option",
			b.mach.Name, c.DeviceAfter, len(mr.entries))
	}
	return mr
}

// refs are the boot options the entries name, in order, those that name one only.
func (mr mirrored) refs(entries []string) []string {
	var out []string
	for _, e := range entries {
		if ref := mr.option[e]; ref != "" {
			out = append(out, ref)
		}
	}
	return out
}

// orderAfter is the system's boot order once the entries are staged and a POST applies them: the options they name
// first, in their order, then the held order's others.
func (mr mirrored) orderAfter(asked, held []string) []string {
	out := mr.refs(asked)
	for _, h := range held {
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// shownAfter is the entries as the mirror shows them once the system's boot order is order: those that name an option
// follow the options' order, each other entry stays in its place.
func (mr mirrored) shownAfter(order []string) []string {
	var named []string
	for _, e := range mr.entries {
		if mr.option[e] != "" {
			named = append(named, e)
		}
	}
	slices.SortStableFunc(named, func(a, b string) int {
		return slices.Index(order, mr.option[a]) - slices.Index(order, mr.option[b])
	})
	out, k := slices.Clone(mr.entries), 0
	for i, e := range out {
		if mr.option[e] != "" {
			out[i] = named[k]
			k++
		}
	}
	return out
}

func TestMirroredFlows(t *testing.T) {
	needs := []string{"mirrored-boot-order", "boot-order", "boot-override"}
	t.Run("staged to the next POST, where it changes the machine's boot order and mode", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			b := bmcOf(t, m)
			mr, sys := mirrorOf(t, b), b.system
			held := slices.Clone(m.DeclaredList(t, sys, "/Boot/BootOrder"))
			slices.Reverse(held)
			b.wantDone("PATCH the system's order, reversed", b.write("PATCH", sys, `{"Boot":{"BootOrder":`+list(held...)+`}}`))
			// The entries staged are those, reversed or as they stand, that move the order the system holds.
			swapped := slices.Clone(mr.entries)
			slices.Reverse(swapped)
			if slices.Equal(mr.orderAfter(swapped, held), held) {
				swapped = slices.Clone(mr.entries)
			}
			after := mr.orderAfter(swapped, held)
			if slices.Equal(after, held) {
				t.Fatalf("machine %s: staging the entries would leave the order %v as it is, so the case proves nothing",
					m.Name, held)
			}
			written := b.mailbox(boxOrder) + b.mailbox(boxMode)
			b.wantDone("PATCH the mode", b.write("PATCH", mr.at, `{"`+mr.mode[1:]+`":["Legacy"]}`))
			b.wantDone("PATCH the order", b.write("PATCH", mr.at, `{"`+mr.pointer[1:]+`":`+list(swapped...)+`}`))
			b.wantAt("before the POST", mr.at, mr.mode, m.Declared(t, mr.at, mr.mode), mr.pointer, list(mr.shownAfter(held)...))
			b.wantAt("before the POST", sys, "/Boot/BootOrder", list(held...))
			if got := b.mailbox(boxOrder) + b.mailbox(boxMode); got != written {
				t.Errorf("the machine holds %q before the POST, want what the system's own write left, %q", got, written)
			}
			b.boot()
			b.wantAt("after the POST", mr.at, mr.mode, `"Legacy"`, mr.pointer, list(swapped...))
			b.wantAt("after the POST", sys, "/Boot/BootSourceOverrideMode", `"Legacy"`)
			b.wantAt("after the POST", sys, "/Boot/BootOrder", list(after...))
			if got := b.mailbox(boxOrder); got != list(after...) {
				t.Errorf("the machine's order after the POST is %s", got)
			}
		})
	})
	t.Run("it shows the machine's order and mode, however they were written", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			b := bmcOf(t, m)
			mr, sys := mirrorOf(t, b), b.system
			reversed := slices.Clone(m.DeclaredList(t, sys, "/Boot/BootOrder"))
			slices.Reverse(reversed)
			b.wantDone("PATCH the system's order", b.write("PATCH", sys, `{"Boot":{"BootOrder":`+list(reversed...)+`}}`))
			b.wantDone("PATCH the system's mode", b.write("PATCH", sys, `{"Boot":{"BootSourceOverrideMode":"Legacy"}}`))
			b.wantAt("after the system's writes", mr.at, mr.pointer, list(mr.shownAfter(reversed)...), mr.mode, `"Legacy"`)
		})
	})
	t.Run("an entry or a mode it does not hold, or a mode list of two, is refused", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			b := bmcOf(t, m)
			mr := mirrorOf(t, b)
			key := func(pointer string) string { return `"` + pointer[1:] + `"` }
			for what, c := range map[string]struct {
				body string
				form profile.Value[profile.Refusal]
			}{
				"an unknown entry": {`{` + key(mr.pointer) + `:["Nowhere"]}`, b.errs.NotInList},
				"an entry twice":   {`{` + key(mr.pointer) + `:` + list(mr.entries[0], mr.entries[0]) + `}`, b.errs.NotInList},
				"an unknown mode":  {`{` + key(mr.mode) + `:["Floppy"]}`, b.errs.NotInList},
				"two modes":        {`{` + key(mr.mode) + `:["UEFI","Legacy"]}`, b.errs.TypeError},
				"an order not array": {`{` + key(mr.pointer) + `:` + quoted(mr.entries[0]) + `}`,
					b.errs.TypeError},
			} {
				b.wantRefused(what, b.write("PATCH", mr.at, c.body), c.form)
			}
			b.boot()
			b.wantAt("after the refusals and a POST", mr.at, mr.pointer, list(mr.entries...))
			if got := b.mailbox(boxOrder) + b.mailbox(boxMode); got != "" {
				t.Errorf("refusals left the machine %q", got)
			}
		})
	})
	t.Run("settings another writer staged that the capability never writes are not shown", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			b := bmcOf(t, m)
			mr := mirrorOf(t, b)
			base := path.Base(mr.at)
			if r := b.m.Do(machine.Command{From: operator, Act: machine.Stage{Computer: "host", Settings: map[string]string{
				base + mr.pointer: mr.entries[0], base + mr.mode: "{"}}}); r.Outcome != machine.Applied {
				t.Fatalf("stage: %+v", r)
			}
			b.boot()
			b.wantAt("applied from another", mr.at, mr.pointer, list(mr.entries...), mr.mode, m.Declared(t, mr.at, mr.mode))
		})
	})
}

// imageOf is an image a slot takes over protocol.
func imageOf(protocol string) string {
	return strings.ToLower(protocol) + "://share.example/iso/install.iso"
}

func insert(image, protocol string) string {
	return `{"Image":"` + image + `","Password":"","TransferProtocolType":"` + protocol + `","UserName":""}`
}

// slotsOf are the paths of the first two slots the machine file gives, and the collection they are in.
func slotsOf(m *machines.M) (one, two string) {
	return m.Path("VirtualMedia", 0), m.Path("VirtualMedia", 1)
}

func TestVirtualMedia(t *testing.T) {
	needs := []string{"virtual-media"}
	t.Run("T-MODEL-209", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			one, two := slotsOf(m)
			for _, bundle := range m.Bundles(t) {
				b := bmcAt(t, m, bundle)
				// How an image is connected is shown only where the captured slot shows it, and a slot captured showing
				// null, as a BMC that does not tell shows it, keeps showing null.
				wantVia := func(slot, what, want string) {
					t.Helper()
					declared := m.Declared(t, slot, "/ConnectedVia")
					if declared == "" || declared == "null" {
						want = declared
					}
					if got, held := b.at(slot, "/ConnectedVia"); held != (want != "") || got != want {
						t.Errorf("%s: %s#/ConnectedVia = %s (held %v), want %q", what, slot, got, held, want)
					}
				}
				keeps, protocol := b.caps.VirtualMedia.EjectKeepsImage, b.caps.VirtualMedia.Protocols[0]
				image, attach := imageOf(protocol), statekey.Attached("host", path.Base(one))
				b.wantDone("InsertMedia", b.write("POST", one+"/Actions/VirtualMedia.InsertMedia", insert(image, protocol)))
				b.wantAt("after the insert", one, "/Inserted", `true`, "/Image", quoted(image), "/TransferProtocolType",
					quoted(protocol))
				wantVia(one, "after the insert", `"URI"`)
				if got := b.mailbox(attach); got != image {
					t.Errorf("the attachment is %q, want the image", got)
				}
				b.wantDone("EjectMedia", b.write("POST", one+"/Actions/VirtualMedia.EjectMedia", `{}`))
				kept := `null`
				if keeps {
					kept = quoted(image)
				}
				b.wantAt("after the eject", one, "/Inserted", `false`, "/Image", kept)
				wantVia(one, "after the eject", `"NotConnected"`)
				if got := b.mailbox(attach); got != "" {
					t.Errorf("the attachment %q survived the eject", got)
				}
				b.wantAt("a slot never used", two, "/Image", m.Declared(t, two, "/Image"))
				b.wantDone("InsertMedia", b.write("POST", two+"/Actions/VirtualMedia.InsertMedia", insert(image, protocol)))
				wantVia(two, "after the insert", `"URI"`)
				b.wantDone("EjectMedia", b.write("POST", two+"/Actions/VirtualMedia.EjectMedia", `{}`))
				wantVia(two, "after the eject", `"NotConnected"`)
				b.wantDone("InsertMedia with credentials", b.write("POST", one+"/Actions/VirtualMedia.InsertMedia",
					`{"Image":"`+image+`","Password":"pw-secret","TransferProtocolType":"`+protocol+
						`","UserName":"user-secret"}`))
				for _, p := range []string{one, b.caps.VirtualMedia.Collection} {
					if a := b.send("GET", p, "", admin); bytes.Contains(a.Body, []byte("secret")) {
						t.Errorf("a credential given to the insert is shown at %s: %s", p, a.Body)
					}
				}
				if got := b.sim.Save().Store; bytes.Contains([]byte(fmt.Sprint(got)), []byte("secret")) {
					t.Errorf("a credential given to the insert is kept: %v", got)
				}
			}
		})
	})
	t.Run("T-MODEL-210", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			one, _ := slotsOf(m)
			b := bmcOf(t, m)
			protocol := b.caps.VirtualMedia.Protocols[0]
			other := b.caps.VirtualMedia.Protocols[1:]
			var foreign string // a DMTF protocol the capability does not list
			for _, p := range []string{"NFS", "CIFS", "TFTP"} {
				if !slices.Contains(b.caps.VirtualMedia.Protocols, p) {
					foreign = p
					break
				}
			}
			web := imageOf(protocol)
			b.wantDone("an insert", b.write("POST", one+"/Actions/VirtualMedia.InsertMedia", insert(web, protocol)))
			b.wantAt("after the insert", one, "/Inserted", `true`, "/TransferProtocolType", quoted(protocol))
			b.wantDone("the eject", b.write("POST", one+"/Actions/VirtualMedia.EjectMedia", `{}`))
			cases := map[string]struct {
				body string
				form string
			}{
				"a protocol not listed":   {insert(strings.ToLower(foreign)+"://share.example/x.iso", foreign), "NotInList"},
				"an unparsable URL":       {insert(strings.ToLower(protocol)+"://bad host/%zz", protocol), "Format"},
				"a port and no host":      {insert(strings.ToLower(protocol)+"://:80/x.iso", protocol), "Format"},
				"a scheme of no protocol": {insert("gopher://share.example/x.iso", protocol), "Format"},
				"a C1 control":            {insert(strings.ToLower(protocol)+"://share.example/\u0085x.iso", protocol), "Format"},
				"a bidi control":          {insert(strings.ToLower(protocol)+"://share.example/\u202ex.iso", protocol), "Format"},
				"a URL with no host":      {insert(strings.ToLower(protocol)+":///x.iso", protocol), "Format"},
				"a bare path":             {insert("x.iso", protocol), "Format"},
				"an empty image":          {insert("", protocol), "Format"},
				"a parameter not taken": {`{"Image":"` + web + `","TransferProtocolType":"` + protocol + `","Speed":"9"}`,
					"Malformed"},
				"no protocol":           {`{"Image":"` + web + `"}`, "Malformed"},
				"an image not a string": {`{"Image":7,"TransferProtocolType":"` + protocol + `"}`, "Malformed"},
				"a protocol not a string": {`{"Image":"` + web + `","TransferProtocolType":["` + protocol + `"]}`,
					"Malformed"},
			}
			if len(other) > 0 {
				// a URL of one protocol's scheme sent over another's
				cases["a URL of another protocol's scheme"] = struct{ body, form string }{
					insert(imageOf(other[0]), protocol), "Format"}
			}
			for what, c := range cases {
				a := b.write("POST", one+"/Actions/VirtualMedia.InsertMedia", c.body)
				b.wantRefused(what, a, map[string]profile.Value[profile.Refusal]{"NotInList": b.errs.NotInList,
					"Format": b.errs.Format, "Malformed": b.errs.Malformed}[c.form])
			}
			b.wantAt("after the refusals", one, "/Inserted", `false`)
			if got := b.mailbox(statekey.Attached("host", path.Base(one))); got != "" {
				t.Errorf("a refused insert attached %q", got)
			}
			b.wantRefused("an eject with a parameter", b.write("POST", one+"/Actions/VirtualMedia.EjectMedia",
				`{"Image":"x"}`), b.errs.Malformed)
		})
	})
	t.Run("an attached slot shows its attachment, even once the store is cleared", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			one, _ := slotsOf(m)
			b := bmcOf(t, m)
			protocol := b.caps.VirtualMedia.Protocols[0]
			image := imageOf(protocol)
			b.wantDone("insert", b.write("POST", one+"/Actions/VirtualMedia.InsertMedia", insert(image, protocol)))
			b.sim.FactoryDefault()
			b.clk.Advance(time.Minute)
			b.wantAt("after a factory default", one, "/Inserted", `true`, "/Image", quoted(image))
			b.wantDone("eject", b.write("POST", one+"/Actions/VirtualMedia.EjectMedia", `{}`))
			b.wantAt("ejected after a factory default", one, "/Image", `null`)
		})
	})
	t.Run("a PATCH of a slot's Inserted is refused and recorded as a write the model cannot carry out", func(t *testing.T) {
		machines.Each(t, needs, func(t *testing.T, m *machines.M) {
			one, _ := slotsOf(m)
			b := bmcOf(t, m)
			a := b.write("PATCH", one, `{"Inserted":true}`)
			b.wantRefused("the PATCH", a, b.errs.NotWritable)
			b.wantAt("after the PATCH", one, "/Inserted", `false`)
			if got := b.sim.Unmodelled(); len(got) == 0 {
				t.Errorf("the PATCH was not recorded")
			}
		})
	})
}

// settingsOf are a staged-settings machine's current and pending settings resources, the attributes the machine file
// gives with their kinds, and where a write of the current settings goes.
type settingsOf struct {
	live, pending, target string
	attrs                 map[string]string   // each attribute's declared JSON
	enums                 map[string][]string // the values the platform tree lists for the attributes it enumerates
	names                 []string
	now, full, refuse     bool
}

// declaredLink is the path the link at pointer of the resource at path gives in the machine file.
func declaredLink(t *testing.T, m *machines.M, path, pointer string) string {
	t.Helper()
	var link string
	if err := json.Unmarshal([]byte(m.Declared(t, path, pointer+"/@odata.id")), &link); err != nil || link == "" {
		t.Fatalf("machine %s links nothing at %s%s: %v", m.Name, path, pointer, err)
	}
	return link
}

func stagedOf(t *testing.T, b *bmc) settingsOf {
	t.Helper()
	m, st := b.mach, b.caps.StagedSettings
	live := strings.ReplaceAll(st.Resource, "{system}", b.system)
	if live == "" {
		live = declaredLink(t, m, b.system, "/Bios")
	}
	s := settingsOf{live: live, pending: declaredLink(t, m, live, "/@Redfish.Settings/SettingsObject"),
		now:  st.ApplyOn == "immediate",
		full: st.Copy == "full", refuse: st.LivePatch == "refuse", attrs: map[string]string{}, enums: b.enums}
	s.target = s.live
	if s.refuse {
		s.target = s.pending
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(m.Declared(t, s.live, "/Attributes")), &raw); err != nil || len(raw) == 0 {
		t.Fatalf("machine %s gives no attributes: %v", m.Name, err)
	}
	for _, n := range slices.Sorted(maps.Keys(raw)) {
		if !strings.Contains(n, "@") {
			s.attrs[n] = string(raw[n])
			s.names = append(s.names, n)
		}
	}
	return s
}

// stagedNeeds are what the staged-settings cases need.
var stagedNeeds = []string{"staged-settings"}

// stagedIn says whether the settings object holds any attribute.
func (s settingsOf) stagedIn(b *bmc) bool {
	text, held := b.at(s.pending, "/Attributes")
	return held && text != "{}"
}

func bios(attrs string) string { return `{"Attributes":{` + attrs + `}}` }

// changed is a value of the kind of a declared one that differs from it, as JSON.
func changed(declared string) string {
	switch declared {
	case "true":
		return "false"
	case "false":
		return "true"
	}
	return `"changed"`
}

// alter is a value of the kind of attribute n's declared one that differs from it: another of its enumeration where
// the platform tree lists one.
func (s settingsOf) alter(n string) string {
	for _, v := range s.enums[n] {
		if quoted(v) != s.attrs[n] {
			return quoted(v)
		}
	}
	return changed(s.attrs[n])
}

// bad is a value attribute n does not take, and the refusal a write of it gets: not in the enumeration, or of
// another kind.
func (s settingsOf) bad(b *bmc, n string) (string, profile.Value[profile.Refusal]) {
	if len(s.enums[n]) > 0 {
		return `"NotAValue"`, b.errs.NotInList
	}
	return wrong(s.attrs[n]), b.errs.TypeError
}

// wrong is a value of another kind than a declared one's, which no setting of its kind takes.
func wrong(declared string) string {
	if declared == "true" || declared == "false" {
		return `"maybe"`
	}
	return `7`
}

func TestStagedAttributes(t *testing.T) {
	t.Run("T-MODEL-223", func(t *testing.T) {
		machines.Each(t, stagedNeeds, func(t *testing.T, m *machines.M) {
			b := bmcOf(t, m)
			s := stagedOf(t, b)
			first := s.names[0]
			pending := m.Declared(t, s.pending, "/Attributes")
			b.wantRefused("an unknown attribute", b.write("PATCH", s.target, bios(`"NoSuchAttribute":"x"`)),
				b.errs.NotWritable)
			for _, n := range s.names {
				value, form := s.bad(b, n)
				b.wantRefused("a value of another kind for "+n, b.write("PATCH", s.target, bios(quoted(n)+`:`+value)), form)
				if len(s.enums[n]) > 0 { // an enumerated attribute is a text too: another kind of value is still a type error
					b.wantRefused("a number for the enumerated "+n, b.write("PATCH", s.target, bios(quoted(n)+`:7`)),
						b.errs.TypeError)
				}
			}
			b.wantRefused("a valid value beside an invalid one", b.write("PATCH", s.target,
				bios(quoted(first)+`:`+s.alter(first)+`,"NoSuchAttribute":"x"`)), b.errs.NotWritable)
			if got, _ := b.at(s.pending, "/Attributes"); got != pending {
				t.Errorf("refused PATCHes staged something: %s, the machine gives %s", got, pending)
			}
			final := map[string]string{}
			for _, n := range s.names {
				b.wantDone("a value of its kind for "+n, b.write("PATCH", s.target, bios(quoted(n)+`:`+s.alter(n))))
				final[n] = s.alter(n)
			}
			if s.attrs[first] == "true" || s.attrs[first] == "false" {
				b.wantDone("a boolean as text", b.write("PATCH", s.target, bios(quoted(first)+`:"`+s.attrs[first]+`"`)))
				b.wantRefused("a boolean as other text", b.write("PATCH", s.target, bios(quoted(first)+`:"maybe"`)),
					b.errs.TypeError)
				final[first] = s.attrs[first]
				b.wantAt("staged as the boolean", s.pending, "/Attributes/"+first, s.attrs[first])
			}
			for _, n := range s.names {
				if s.now {
					b.wantAt("the current settings", s.live, "/Attributes/"+n, final[n])
				} else {
					b.wantAt("the current settings", s.live, "/Attributes/"+n, s.attrs[n])
				}
			}
		})
	})
	t.Run("the settings object takes a PATCH of its own", func(t *testing.T) {
		machines.Each(t, stagedNeeds, func(t *testing.T, m *machines.M) {
			b := bmcOf(t, m)
			s := stagedOf(t, b)
			n := s.names[0]
			b.wantDone("PATCH the settings object", b.write("PATCH", s.pending, bios(quoted(n)+`:`+s.alter(n))))
			b.wantAt("staged", s.pending, "/Attributes/"+n, s.alter(n))
		})
	})
}

func TestStagedBios(t *testing.T) {
	walk := func(t *testing.T, b *bmc) {
		t.Helper()
		s := stagedOf(t, b)
		stage := map[string]string{}
		for _, n := range s.names {
			stage[n] = s.alter(n)
		}
		var parts []string
		for _, n := range s.names {
			parts = append(parts, quoted(n)+`:`+stage[n])
		}
		b.wantDone("stage", b.write("PATCH", s.target, bios(strings.Join(parts, ","))))
		check := func(when string, applied bool) {
			t.Helper()
			for _, n := range s.names {
				want := s.attrs[n]
				if applied {
					want = stage[n]
				}
				b.wantAt(when, s.live, "/Attributes/"+n, want)
			}
			if pending := s.stagedIn(b); !s.full && pending == applied {
				t.Errorf("%s: the settings object holds attributes %v, want %v", when, pending, !applied)
			}
		}
		check("before power-on", s.now)
		b.power(machine.On)
		check("while powering on", s.now)
		b.clk.Advance(powerOn - time.Nanosecond)
		check("a moment before the first POST state", s.now)
		b.clk.Advance(time.Nanosecond)
		check("at the first POST state", true)
		b.clk.Advance(time.Hour)
		check("an hour on", true)
	}
	t.Run("T-MODEL-224", func(t *testing.T) {
		machines.Each(t, stagedNeeds, func(t *testing.T, m *machines.M) {
			walk(t, bmcOf(t, m))
			hung := bmcOf(t, m)
			if r := hung.m.Do(machine.Command{From: operator, Act: machine.Fault{Target: "host",
				Name: statekey.FaultPostHang, Arg: cpuInit}}); r.Outcome != machine.Applied {
				t.Fatalf("post-hang: %+v", r)
			}
			walk(t, hung)
			if got := hung.mailbox(statekey.Region("host", statekey.BootProgress)); got != cpuInit {
				t.Errorf("under post-hang boot progress is %q, want %s", got, cpuInit)
			}
		})
	})
}

// Settings another writer staged in a form the behaviour never writes are not shown, and every body stays JSON.
func TestForeignSettings(t *testing.T) {
	machines.Each(t, stagedNeeds, func(t *testing.T, m *machines.M) {
		b := bmcOf(t, m)
		s := stagedOf(t, b)
		n := s.names[0]
		if r := b.m.Do(machine.Command{From: operator, Act: machine.Stage{Computer: "host", Settings: map[string]string{
			n: "Disabled", "Unnamed/Setting": "{"}, Now: s.now}}); r.Outcome != machine.Applied {
			t.Fatalf("stage: %+v", r)
		}
		b.wantAt("staged by another", s.live, "/Attributes/"+n, s.attrs[n])
		if s.stagedIn(b) && !s.full {
			t.Errorf("a value that is no JSON is shown as pending")
		}
		b.boot()
		b.wantAt("applied from another", s.live, "/Attributes/"+n, s.attrs[n])
	})
}
