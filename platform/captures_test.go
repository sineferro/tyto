// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/platform"
)

const (
	machineRef = "captures: [{machine: bmc-1, on: [sw1], levels: {rly: REL-1.0}}]"
	dupDefect  = "{path: /redfish/v1/Oem/Dup, breaks: duplicate-name}"
	badDefect  = "{path: /redfish/v1/Oem/Bad, breaks: invalid-text}"
)

func TestCaptureSets(t *testing.T) {
	unselected := "controllers/bmc/STD-1.0.3.yaml"
	got, err := platform.CaptureSets(tree(map[string]string{unselected: base[bmcSet], bmc8Set: base[rly2Set]}))
	if want := []string{"bmc/STD-1.0.1", "bmc/STD-1.0.3"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("CaptureSets = %q, %v; want %q: the sets that list captures, one no bundle selects too", got, err, want)
	}
	_, err = platform.CaptureSets(tree(map[string]string{unselected: "apiVersion: tyto/v1\nkind: ControllerSet\nnone: 1\n"}))
	if !errors.Is(err, platform.ErrMalformed) {
		t.Errorf("a set file no bundle selects that does not read: CaptureSets = %v, want ErrMalformed", err)
	}
}

// A capture a set lists names a machine or a sanitized capture, and may declare the defects it holds.
func TestCapture(t *testing.T) {
	loaded := func(ref string) (*platform.Platform, error) {
		return platform.Load(tree(edit(bmcSet, machineRef, "captures: ["+ref+"]")), b1)
	}
	for _, c := range []struct {
		name, ref string
		want      platform.Capture
	}{
		{"a machine alone", "{machine: bmc-1}", platform.Capture{Machine: "bmc-1"}},
		{"a sanitized capture alone", "{sanitized: bmc-1.cap_2}", platform.Capture{Sanitized: "bmc-1.cap_2"}},
		{"a sanitized capture with levels", "{sanitized: cap, levels: {rly: REL-1.0}}",
			platform.Capture{Sanitized: "cap", Levels: map[string]string{"rly": "REL-1.0"}}},
		{"a machine with its switches and a defect", "{machine: bmc-1, on: [sw1], defects: [" + dupDefect + "]}",
			platform.Capture{Machine: "bmc-1", On: []string{"sw1"},
				Defects: []platform.Defect{{Path: "/redfish/v1/Oem/Dup", Breaks: redfish.DuplicateName}}}},
		{"a sanitized capture with two defects", "{sanitized: cap, defects: [" + dupDefect + ", " + badDefect + "]}",
			platform.Capture{Sanitized: "cap", Defects: []platform.Defect{
				{Path: "/redfish/v1/Oem/Dup", Breaks: redfish.DuplicateName},
				{Path: "/redfish/v1/Oem/Bad", Breaks: redfish.InvalidText}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := loaded(c.ref)
			if err != nil {
				t.Fatalf("Load = %v", err)
			}
			if got := p.Sets["bmc"].Primary(); !reflect.DeepEqual(got, c.want) {
				t.Errorf("reference = %+v, want %+v", got, c.want)
			}
		})
	}
	for _, c := range []struct {
		name, ref string
		want      error
	}{
		{"a machine and a sanitized capture", "{machine: bmc-1, sanitized: cap}", platform.ErrMalformed},
		{"neither", "{levels: {rly: REL-1.0}}", platform.ErrMalformed},
		{"switches with a sanitized capture", "{sanitized: cap, on: [sw1]}", platform.ErrMalformed},
		{"a host power of a machine", "{machine: bmc-1, hostPower: off}", platform.ErrMalformed},
		{"a sanitized capture that is not an id", "{sanitized: ../secret}", platform.ErrMalformed},
		{"a sanitized capture of a level the controller lacks", "{sanitized: cap, levels: {rly: REL-0.9}}",
			platform.ErrReference},
		{"a defect of a word outside the vocabulary", "{sanitized: cap, defects: [" +
			"{path: /redfish/v1/Oem/Dup, breaks: truncated}]}", platform.ErrMalformed},
		{"a defect of no word", "{sanitized: cap, defects: [{path: /redfish/v1/Oem/Dup}]}", platform.ErrMalformed},
		{"a defect of no path", "{sanitized: cap, defects: [{breaks: duplicate-name}]}", platform.ErrMalformed},
		{"a path declared twice", "{sanitized: cap, defects: [" + dupDefect + ", " +
			"{path: /redfish/v1/Oem/Dup, breaks: invalid-text}]}", platform.ErrMalformed},
		{"a defect with a field it has not", "{sanitized: cap, defects: [" +
			"{path: /redfish/v1/Oem/Dup, breaks: duplicate-name, why: x}]}", platform.ErrMalformed},
		{"more defects than a capture holds", "{sanitized: cap, defects: [" + strings.TrimSuffix(
			strings.Repeat("{path: /a, breaks: invalid-text}, ", 65), ", ") + "]}", platform.ErrMalformed},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := loaded(c.ref)
			if !errors.Is(err, c.want) || p != nil {
				t.Fatalf("Load = %v, %v; want %v", p, err, c.want)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("error %q quotes the input", err)
			}
		})
	}
}

// Whatever a set lists, a tree loads with at most 16 captures, each of exactly one of its two forms and within its limits,
// none twice and none showing the conditions of another, or is refused in words that quote nothing.
func FuzzCaptures(f *testing.F) {
	for _, seed := range []string{"[]", "[{machine: bmc-1}]", "[{sanitized: cap}]", "[{machine: bmc-1, sanitized: cap}]",
		"[{}]", "[{sanitized: cap, on: [sw1]}]", "[{sanitized: cap, defects: [" + dupDefect + "]}]",
		"[{machine: bmc-1, defects: [" + dupDefect + ", " + badDefect + "]}]", "[{sanitized: cap, defects: [{path: /x}]}]",
		"[{sanitized: cap, defects: [" + dupDefect + ", " + dupDefect + "]}]", "[{sanitized: ../x}]",
		"[{sanitized: cap, defects: 1}]", "[{sanitized: cap, levels: {rly: REL-1.0}}]",
		"[{sanitized: cap, levels: {rly: REL-2.0}}]", "[{machine: bmc-1}, {sanitized: cap}]",
		"[{machine: bmc-1}, {machine: bmc-1}]",
		"[{machine: bmc-1, on: [sw1]}, {machine: bmc-1, on: [sw1, sw1]}]", "[{sanitized: a}, {sanitized: a, unit: u1}]",
		"[{machine: bmc-1}, {sanitized: cap, hostPower: off}]", "[{machine: bmc-1}, {sanitized: cap, hostPower: on}]",
		"[{machine: bmc-1, hostPower: off}]", "[{sanitized: cap, unit: u1}, {sanitized: cap2, unit: u1}]",
		"[{sanitized: cap, unit: U1}]", "[{sanitized: cap, states: [a, a]}]", "[{sanitized: cap, states: [no-such]}]",
		"[{sanitized: a, levels: {rly: REL-1.0}}, {sanitized: b, levels: {rly: REL-1.0}}]", "{machine: bmc-1}", "[1]", "[[]]",
		"[" + strings.TrimSuffix(strings.Repeat("{sanitized: c1, unit: a}, ", 17), ", ") + "]"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, list string) {
		p, err := platform.Load(tree(edit(bmcSet, machineRef, "captures: "+list)), b1)
		if err != nil {
			if !words.MatchString(strings.TrimPrefix(err.Error(), "platform: set bmc/STD-1.0.1 ")) &&
				!errors.Is(err, platform.ErrMalformed) && !errors.Is(err, platform.ErrTooLarge) &&
				!errors.Is(err, platform.ErrReference) && !errors.Is(err, platform.ErrKey) {
				t.Fatalf("refused as %v", err)
			}
			return
		}
		caps := p.Sets["bmc"].Captures
		if len(caps) < 1 || len(caps) > 16 {
			t.Fatalf("loaded %d captures", len(caps))
		}
		for i, c := range caps {
			if (c.Machine == "") == (c.Sanitized == "") || c.Sanitized != "" && len(c.On) > 0 || len(c.Defects) > 64 ||
				c.HostPower != "" && (c.HostPower != platform.PowerOff || c.Machine != "") || len(c.States) > 8 ||
				len(c.Unit) > 32 || c.Unit != strings.ToLower(c.Unit) {
				t.Fatalf("loaded the capture %+v", c)
			}
			for _, d := range caps[:i] {
				if c.Machine == d.Machine && c.Sanitized == d.Sanitized && slices.Equal(slices.Sorted(slices.Values(c.On)),
					slices.Sorted(slices.Values(d.On))) {
					t.Fatalf("loaded %+v twice", c)
				}
			}
			seen := map[string]bool{}
			for _, d := range c.Defects {
				if seen[d.Path] || d.Path == "" || d.Breaks != redfish.DuplicateName && d.Breaks != redfish.InvalidText {
					t.Fatalf("loaded the defect %+v", d)
				}
				seen[d.Path] = true
			}
		}
	})
}

// Captures of two machines, or of one machine on different switches, are two captures: only the same one twice is refused.
func TestCapturesDiffer(t *testing.T) {
	for _, c := range []struct {
		name, list string
		want       error
	}{
		{"two machines", "[{machine: bmc-1}, {machine: bmc-2, levels: {rly: REL-1.0}}]", nil},
		{"a machine on other switches", "[{machine: bmc-1}, {machine: bmc-1, on: [sw1], levels: {rly: REL-1.0}}]", nil},
		{"a machine and a sanitized capture", "[{machine: bmc-1}, {sanitized: bmc-1, levels: {rly: REL-1.0}}]", nil},
		{"the same machine twice", "[{machine: bmc-1}, {machine: bmc-1, levels: {rly: REL-1.0}}]", platform.ErrMalformed},
		{"the same switches in another order", "[{machine: bmc-1, on: [sw1, sw2]}, {machine: bmc-1, on: [sw2, sw1], " +
			"levels: {rly: REL-1.0}}]", platform.ErrMalformed},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := platform.Load(tree(edit(bmcSet, machineRef, "captures: "+c.list)), b1)
			if !errors.Is(err, c.want) || (c.want == nil) != (p != nil) {
				t.Fatalf("Load = %v, %v; want %v", p, err, c.want)
			}
		})
	}
}

// No two captures of a set show the same conditions, but for a machine beside a sanitized capture: the machine is the
// capture as scenarios start it, so it shows the conditions the capture does.
func TestCapturesConditions(t *testing.T) {
	for _, c := range []struct {
		name, list string
		want       error
	}{
		{"two sanitized captures", "[{sanitized: a}, {sanitized: b}]", platform.ErrMalformed},
		{"two machines", "[{machine: bmc-1}, {machine: bmc-2}]", platform.ErrMalformed},
		{"two sanitized captures of other units", "[{sanitized: a, unit: u1}, {sanitized: b, unit: u2}]", nil},
		{"a sanitized capture, then a machine", "[{sanitized: cap}, {machine: bmc-1}]", nil},
		{"a machine, then a sanitized capture", "[{machine: bmc-1}, {sanitized: cap}]", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := platform.Load(tree(edit(bmcSet, machineRef, "captures: "+c.list)), b1)
			if !errors.Is(err, c.want) || (c.want == nil) != (p != nil) {
				t.Fatalf("Load = %v, %v; want %v", p, err, c.want)
			}
		})
	}
}

const statesHead = "apiVersion: tyto/v1\nkind: States\nentries:\n"

// states is the tree with a states.yaml of body and the base BMC set's capture tagged as listed.
func statesTree(body, listed string) fstest.MapFS {
	return tree(map[string]string{"states.yaml": body,
		bmcSet: strings.Replace(base[bmcSet], captureLine, "captures: ["+listed+"]\n", 1)})
}

// A tree declares states as ids of lower-case words, and a capture names only states the tree declares.
func TestStates(t *testing.T) {
	const own = "{machine: bmc-1, on: [sw1], levels: {rly: REL-1.0}"
	for _, c := range []struct {
		name, body, listed string
		want               error
	}{
		{"a declared state, named", statesHead + "  psu2-pulled: {what: a supply pulled}\n", own + ", states: [psu2-pulled]}",
			nil},
		{"a declared state, named by no capture here", statesHead + "  psu2-pulled: {what: a supply pulled}\n", own + "}", nil},
		{"no states at all", "", own + "}", nil},
		{"a state named and not declared", "", own + ", states: [psu2-pulled]}", platform.ErrReference},
		{"a state named, others declared", statesHead + "  fan3-failed: {what: x}\n", own + ", states: [psu2-pulled]}",
			platform.ErrReference},
		{"a state of capitals", statesHead + "  Fan: {what: x}\n", own + "}", platform.ErrMalformed},
		{"a state of an underscore", statesHead + "  fan_3: {what: x}\n", own + "}", platform.ErrMalformed},
		{"a state with a member it has not", statesHead + "  fan3: {what: x, why: y}\n", own + "}", platform.ErrMalformed},
		{"a file of another kind", "apiVersion: tyto/v1\nkind: Divergences\nentries: {}\n", own + "}", platform.ErrVersion},
		{"sixty-five states", statesHead + manyStates(65), own + "}", platform.ErrMalformed},
		{"sixty-four states", statesHead + manyStates(64), own + "}", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			fsys := statesTree(c.body, c.listed)
			if c.body == "" {
				delete(fsys, "states.yaml")
			}
			p, err := platform.Load(fsys, b1)
			if !errors.Is(err, c.want) || (c.want == nil) != (p != nil) {
				t.Fatalf("Load = %v, %v; want %v", p, err, c.want)
			}
			for _, quoted := range []string{"psu2", "Fan", "fan_3", "fan3", "why"} {
				if err != nil && strings.Contains(err.Error(), quoted) {
					t.Errorf("error %q quotes the input", err)
				}
			}
		})
	}
}

func manyStates(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "  s%s: {what: x}\n", strings.Repeat("a", i%20)+string(rune('a'+i/20)))
	}
	return b.String()
}

// Whatever a states file holds, a tree loads with at most 64 states, each an id of words, or is refused in words that quote
// nothing.
func FuzzStatesFile(f *testing.F) {
	for _, seed := range []string{statesHead, statesHead + "  psu2-pulled: {what: a supply pulled}\n",
		statesHead + "  Fan: {what: x}\n", statesHead + "  a: {what: x}\n  a: {what: y}\n", "kind: States\n",
		statesHead + "  fan--3: {}\n", statesHead + "  " + strings.Repeat("a", 65) + ": {}\n", statesHead + manyStates(65),
		"apiVersion: tyto/v1\nkind: States\nentries: []\n", "", "\x00"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, body string) {
		fsys := tree(map[string]string{"states.yaml": body})
		if body == "" {
			delete(fsys, "states.yaml")
		}
		p, err := platform.Load(fsys, b1)
		if err != nil {
			if !errors.Is(err, platform.ErrMalformed) && !errors.Is(err, platform.ErrVersion) &&
				!errors.Is(err, platform.ErrTooLarge) {
				t.Fatalf("refused as %v", err)
			}
			if len(err.Error()) > 120 {
				t.Fatalf("refused in %d bytes, which may quote the file", len(err.Error()))
			}
			return
		}
		if len(p.States.Entries) > 64 {
			t.Fatalf("loaded %d states", len(p.States.Entries))
		}
		for name := range p.States.Entries {
			if !capdir.ValidState(name) {
				t.Fatalf("loaded the state %q", name)
			}
		}
	})
}
