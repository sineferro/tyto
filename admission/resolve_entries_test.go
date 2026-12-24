// SPDX-License-Identifier: BSD-3-Clause

package admission_test

import (
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/admission"
)

const (
	pairSet = "platforms/pair/controllers/bmc/L1.yaml"
	pairOne = "captures: [{machine: pair, levels: {near: L1, far: L1}}]"
)

// farGone is the pair tree whose primary capture has its far controller dark, and with a second entry the capture in which
// the far controller answers, which the roost holds as a sanitized capture.
func farGone(second string) []machines.Change {
	return []machines.Change{
		machines.Replace("machines/pair.yaml", "Version: PAIR-ALPHA-STD-L2.img", "Version: PAIR-ALPHA-STD-L1.img"),
		machines.Captured("pair", "pairfull", "pair"),
		machines.Replace(pairSet, pairOne, "captures: [{machine: pair, on: [dark-far], levels: {near: L1}}"+second+"]")}
}

const fullEntry = ", {sanitized: pairfull, levels: {near: L1, far: L1}, unit: u1}"

func answered(res *admission.Resolved) map[string]bool {
	out := map[string]bool{}
	for _, r := range res.Relays() {
		out[r.ID] = r.Answered
	}
	return out
}

func TestResolveEntries(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-312", func(t *testing.T) {
		req := admission.Request{Platform: "pair", Bundle: "b1"}
		t.Run("a start that names no capture serves the primary", func(t *testing.T) {
			res, err := resolved(t, "pair", "b1", farGone(fullEntry)...)
			if err != nil {
				t.Fatalf("Resolve = %v", err)
			}
			if got := answered(res); !got["near"] || got["far"] {
				t.Errorf("answered %v; want the primary, in which near answers and far is dark", got)
			}
		})
		t.Run("a start that names an entry serves it, held to the levels the entry records", func(t *testing.T) {
			named := req
			named.Capture = &admission.Capture{Sanitized: "pairfull"}
			res, err := started(t, named, farGone(fullEntry)...)
			if got := answered(res); err != nil || !got["near"] || !got["far"] {
				t.Errorf("Resolve = %v, %v; want the entry, in which near and far answer", got, err)
			}
		})
		t.Run("a start of the primary needs no other entry, which may be absent or refused", func(t *testing.T) {
			for name, second := range map[string]string{"absent": ", {sanitized: nothere, unit: u1}",
				"refused": ", {sanitized: pairfull, hostPower: off, levels: {near: L1, far: L1}}"} {
				if _, err := started(t, req, farGone(second)...); err != nil {
					t.Errorf("an entry that is %s: Resolve = %v, want the primary served", name, err)
				}
			}
		})
		t.Run("a start that names a directory beside a listed capture is no start of the entry", func(t *testing.T) {
			named := req
			named.Capture = &admission.Capture{Dir: t.TempDir(), Sanitized: "pairfull"}
			_, err := started(t, named, farGone(fullEntry)...)
			wantKind(t, "a directory and an entry", err, admission.KindCapture, "")
		})
		t.Run("a joined controller takes its templates from a set whose primary saw it, not another entry", func(t *testing.T) {
			r := openRoost(t, machines.Crafted(t, machines.Replace("platforms/pair/controllers/bmc/L2.yaml",
				"captures: [{machine: pair, on: [dark-far], levels: {near: L1}}]",
				"captures: [{machine: pair, on: [dark-far], levels: {near: L1}}, {machine: pair, levels: {near: L1, far: L1}}]")))
			p, err := r.Platform("pair", "b2")
			if err != nil {
				t.Fatal(err)
			}
			if got := p.Sets["far"].CaptureSet; got != "bmc/L1" {
				t.Errorf("the far controller at b2 takes its templates from %s, want bmc/L1", got)
			}
		})
		t.Run("the same capture, not listed, is held to the primary's levels", func(t *testing.T) {
			named := req
			named.Capture = &admission.Capture{Sanitized: "pairfull"}
			_, err := started(t, named, farGone("")...)
			wantKind(t, "a capture that is no entry", err, admission.KindKey, "")
		})
	})
}

// started is the start req of the roost crafted with changes.
func started(t *testing.T, req admission.Request, changes ...machines.Change) (*admission.Resolved, error) {
	t.Helper()
	return resolveBounded(t, machines.Crafted(t, changes...), req)
}

func TestEntryDefects(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-313", func(t *testing.T) {
		const dup, at = `{"Name":"first","Name":"second"}`, "/redfish/v1/Oem/Dup"
		roostOf := func(declaredAt string, grown ...string) []machines.Change {
			changes := []machines.Change{machines.Captured("stage", capName, "plain"),
				machines.Captured("stage", "morecap", "plain"),
				machines.Replace(stageSet, "captures: [{machine: stage}]", "captures: [{sanitized: "+capName+
					"}, {sanitized: morecap, unit: u1, defects: [{path: \""+declaredAt+"\", breaks: duplicate-name}]}]"),
				machines.Remove("machines/stage.yaml")}
			for _, name := range grown {
				changes = append(changes, func(dir string) error { grow(t, dir, name, at, dup); return nil })
			}
			return changes
		}
		primary := admission.Request{Platform: "stage"}
		second := admission.Request{Platform: "stage", Capture: &admission.Capture{Sanitized: "morecap"}}
		t.Run("an entry's declaration holds for its own capture", func(t *testing.T) {
			for name, req := range map[string]admission.Request{"the primary": primary, "the entry": second} {
				if _, err := started(t, req, roostOf(at, "morecap")...); err != nil {
					t.Errorf("%s: Resolve = %v, want it taken", name, err)
				}
			}
		})
		t.Run("a declaration on the entry does not cover the primary", func(t *testing.T) {
			_, err := started(t, primary, roostOf(at, capName, "morecap")...)
			wantKind(t, "the primary", err, admission.KindCapture, stageSet)
		})
		t.Run("a stated row at the entry's declared path refuses the entry alone", func(t *testing.T) {
			const stated = "/redfish/v1/Systems/1"
			if _, err := started(t, primary, roostOf(stated)...); err != nil {
				t.Errorf("the primary: Resolve = %v, want it taken", err)
			}
			_, err := started(t, second, roostOf(stated)...)
			wantKind(t, "the entry", err, admission.KindReference, stageSet)
		})
	})
}
