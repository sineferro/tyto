// SPDX-License-Identifier: BSD-3-Clause

package roostcheck

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/testing/machines"
)

const (
	listed  = "captures: [{machine: stage}]"
	pairSet = "platforms/pair/controllers/bmc/L1.yaml"
	pairOne = "captures: [{machine: pair, levels: {near: L1, far: L1}}]"
)

// declared writes the states of the stage tree, each with a word of what it is.
func declared(names ...string) machines.Change {
	var b strings.Builder
	b.WriteString("apiVersion: roost/v1\nkind: States\nentries:\n")
	for _, n := range names {
		fmt.Fprintf(&b, "  %s: {what: a state}\n", n)
	}
	return machines.Write("platforms/stage/states.yaml", b.String())
}

// A list of the most captures a set takes is checked, those the checkout does not hold told of once, by their set.
func TestAbsentCaptures(t *testing.T) {
	t.Parallel()
	var list strings.Builder
	list.WriteString("[{machine: stage}")
	var gone []string
	for i := 1; i < 16; i++ {
		fmt.Fprintf(&list, ", {sanitized: far%d, unit: u%d}", i, i)
		gone = append(gone, fmt.Sprintf("/captures/%d", i))
	}
	report, err := besides(CheckRoost(t.Context(), machines.Crafted(t,
		machines.Replace(setOf("stage"), listed, "captures: "+list.String()+"]"))))
	if want := []string{setOf("stage") + " lists what is not in captures/sanitized: " + strings.Join(gone, ", ")}; err != nil ||
		!slices.Equal(report, want) {
		t.Errorf("CheckRoost = %v, %v; want it taken, %v listed", report, err, want)
	}
}

// The entries of one machine on different switches are each started by the check.
func TestCapturesOnSwitches(t *testing.T) {
	t.Parallel()
	switches := machines.Replace("machines/stage.yaml", "\nplatform: stage\n", "\nplatform: stage\nswitches: [alpha, beta]\n")
	dir := machines.Crafted(t, switches, machines.Replace(setOf("stage"), listed,
		"captures: [{machine: stage}, {machine: stage, on: [alpha], unit: a}, {machine: stage, on: [beta], unit: b}]"))
	if report, err := besides(CheckRoost(t.Context(), dir)); err != nil || len(report) != 0 {
		t.Errorf("CheckRoost = %v, %v; want it taken in silence", report, err)
	}
}

// besides is what a check lists beside the notices of the test roost as it is, whose platforms with physics are made up.
func besides(report []string, err error) ([]string, error) {
	const notice = "/hardware.yaml: /physics: every number is invented"
	return slices.DeleteFunc(report, func(line string) bool {
		return line == "platforms/gpu-node"+notice || line == "platforms/liquid-tray"+notice
	}), err
}

// twoPowers is the pair tree with a capture of it host on and one host off, beside the primary machine.
func twoPowers(entry string, more ...machines.Change) []machines.Change {
	return append([]machines.Change{machines.Captured("pair", "pairon", "pair"),
		machines.CapturedOff("pair", "pairoff", "pair"),
		machines.Replace(pairSet, pairOne, "captures: [{machine: pair, levels: {near: L1, far: L1}}, "+entry+"]")}, more...)
}

// refusedTags says whether err refuses the capture of a set for its tags.
func refusedTags(err error, at string) bool {
	return refusedAs(err, admission.KindTags) && strings.HasPrefix(err.Error(), at+" is refused: a capture's tags do not hold")
}

func TestCaptureHostPower(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-310", func(t *testing.T) {
		const bootSet = "platforms/boot/controllers/bmc/L1.yaml"
		bootOff := machines.Replace("machines/boot.yaml", `PowerState: "On"`, `PowerState: "Off"`)
		for _, c := range []struct {
			name, listed string
			taken        bool
		}{
			{"a machine that shows the host off, untagged, for a machine's power is not held to a tag", "[{machine: boot}]",
				true},
			{"a primary capture that shows the host off, tagged so", "[{sanitized: bootoff, hostPower: off}, " +
				"{machine: boot, unit: u1}]", true},
			{"a primary capture that shows the host off, untagged", "[{sanitized: bootoff}, {machine: boot, unit: u1}]", false},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				report, err := besides(CheckRoost(t.Context(), machines.Crafted(t, bootOff,
					machines.Captured("boot", "bootoff", "plain"),
					machines.Replace(bootSet, "captures: [{machine: boot}]", "captures: "+c.listed))))
				switch {
				case c.taken && (err != nil || len(report) != 0):
					t.Errorf("CheckRoost = %v, %v; want it taken", report, err)
				case !c.taken && !refusedTags(err, bootSet):
					t.Errorf("CheckRoost = %v, want the tags refused at %s", err, bootSet)
				}
			})
		}
		for _, c := range []struct {
			name, entry string
			taken       bool
		}{
			{"a capture that shows the host off, tagged so", "{sanitized: pairoff, hostPower: off, levels: {far: L1}}", true},
			{"a capture that shows the host on, untagged", "{sanitized: pairon, levels: {near: L1, far: L1}, unit: u1}", true},
			{"a capture that shows the host on, tagged off", "{sanitized: pairon, hostPower: off, levels: {near: L1, far: L1}}",
				false},
			{"a capture that shows the host off, untagged", "{sanitized: pairoff, levels: {far: L1}}", false},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				report, err := besides(CheckRoost(t.Context(), machines.Crafted(t, twoPowers(c.entry)...)))
				switch {
				case c.taken && (err != nil || len(report) != 0):
					t.Errorf("CheckRoost = %v, %v; want it taken", report, err)
				case !c.taken && !refusedTags(err, pairSet):
					t.Errorf("CheckRoost = %v, want the tags refused at %s", err, pairSet)
				}
			})
		}
		unbound := machines.Replace(pairSet, "  - {at: \"/redfish/v1/Systems/1#/PowerState\", source: host.power}\n", "")
		for _, c := range []struct {
			name, entry string
			taken       bool
		}{
			{"a tree that binds no host power, a capture untagged", "{sanitized: pairoff, levels: {far: L1}}", true},
			{"a tree that binds no host power, a capture tagged off", "{sanitized: pairoff, hostPower: off, levels: {far: L1}}",
				false},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				report, err := besides(CheckRoost(t.Context(), machines.Crafted(t, twoPowers(c.entry, unbound)...)))
				switch {
				case c.taken && (err != nil || len(report) != 0):
					t.Errorf("CheckRoost = %v, %v; want it taken, since nothing shows the power", report, err)
				case !c.taken && !refusedTags(err, pairSet):
					t.Errorf("CheckRoost = %v, want the tags refused at %s", err, pairSet)
				}
			})
		}
	})
}

// heldStage is the stage tree whose primary capture is a sanitized capture of the roost, the crawl of the stage machine,
// with the machine gone, and the captures beside it: more are further sanitized captures of the machine, named.
func heldStage(t *testing.T, list string, more ...machines.Change) string {
	t.Helper()
	changes := append([]machines.Change{machines.Captured("stage", "stagecap", "plain")}, more...)
	return machines.Crafted(t, append(changes, machines.Replace(setOf("stage"), listed, "captures: "+list),
		machines.Remove("machines/stage.yaml"))...)
}

func TestCaptureEntriesAreChecked(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-311", func(t *testing.T) {
		const set = "platforms/stage/controllers/bmc/L1.yaml"
		t.Run("an entry that is no capture refuses the roost at its set", func(t *testing.T) {
			_, err := CheckRoost(t.Context(), heldStage(t, "[{sanitized: stagecap}, {sanitized: junk, unit: u1}]",
				machines.Write("captures/sanitized/junk/capture.json", "{}\n")))
			if !refusedAs(err, admission.KindCapture) || !strings.HasPrefix(err.Error(), set+" is refused") {
				t.Errorf("CheckRoost = %v, want the capture refused at %s", err, set)
			}
		})
		t.Run("an entry the checkout does not hold is listed, and the rest is checked", func(t *testing.T) {
			report, err := besides(CheckRoost(t.Context(), heldStage(t, "[{sanitized: stagecap}, {sanitized: gone, unit: u1}]")))
			want := set + " lists what is not in captures/sanitized: /captures/1"
			if err != nil || len(report) != 1 || report[0] != want {
				t.Errorf("CheckRoost = %v, %v; want it taken, %q listed", report, err, want)
			}
		})
		t.Run("an entry is admitted at a bundle that takes its templates from the set that lists it", func(t *testing.T) {
			// The tree's first bundle runs the level-1 set, whose key a capture of the level-2 image does not show.
			report, err := besides(CheckRoost(t.Context(), machines.Crafted(t,
				machines.Replace("machines/levels.yaml", "switches: [l2]", "switches: [l2, extra]"),
				machines.Replace("platforms/levels/controllers/bmc/L2.yaml", "captures: [{machine: levels, on: [l2]}]",
					"captures: [{machine: levels, on: [l2]}, {machine: levels, on: [l2, extra], unit: u1}]"))))
			if err != nil || len(report) != 0 {
				t.Errorf("CheckRoost = %v, %v; want it taken in silence", report, err)
			}
		})
		t.Run("a property that an alarm sets is told where none of the captures has it, once each was read", func(t *testing.T) {
			const system = "/redfish/v1/Systems/1#"
			alarm := machines.Replace("platforms/stage/hardware.yaml", "power:\n  sources",
				"alarms:\n  out: {when: {key: host.power, is: \"on\"}, set: "+
					"[{at: \""+system+"/Name\", to: Out}, {at: \""+system+"/None\", to: Out}]}\npower:\n  sources")
			const line = "platforms/stage/hardware.yaml: /alarms/out/set/1/at: a place that no capture of the tree has, so the " +
				"alarm never shows it"
			const gone = set + " lists what is not in captures/sanitized: /captures/1"
			for list, want := range map[string][]string{
				"[{sanitized: stagecap}]":                              {line},
				"[{sanitized: stagecap}, {sanitized: more, unit: u1}]": {line},
				"[{sanitized: stagecap}, {sanitized: gone, unit: u1}]": {gone},
			} {
				dir := heldStage(t, list, machines.Captured("stage", "more", "plain"), alarm)
				report, err := besides(CheckRoost(t.Context(), dir))
				if err != nil || !slices.Equal(report, want) {
					t.Errorf("of %s CheckRoost = %q, %v; want %q", list, report, err, want)
				}
			}
		})
		t.Run("an entry that is held is taken in silence", func(t *testing.T) {
			report, err := besides(CheckRoost(t.Context(), heldStage(t, "[{sanitized: stagecap}, {sanitized: more, unit: u1}]",
				machines.Captured("stage", "more", "plain"))))
			if err != nil || len(report) != 0 {
				t.Errorf("CheckRoost = %v, %v; want it taken in silence", report, err)
			}
		})
	})
}

func TestCaptureRecord(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-316", func(t *testing.T) {
		const set = "platforms/stage/controllers/bmc/L1.yaml"
		stage := func(t *testing.T, entries string, more ...machines.Change) string {
			return heldStage(t, "[{sanitized: stagecap}, "+entries+"]", append([]machines.Change{declared("s1", "s2"),
				machines.Captured("stage", "more", "plain")}, more...)...)
		}
		// A second entry names s2, so that no declared state is left unnamed beside the one the case is about.
		both := ", {sanitized: far1, states: [s2], unit: u2}"
		for _, c := range []struct {
			name, entries string
			more          []machines.Change
			taken         bool
		}{
			{"states recorded and tagged alike", "{sanitized: more, states: [s1], unit: u1}" + both,
				[]machines.Change{machines.Tagged("more", "s1")}, true},
			{"states recorded, one more tagged", "{sanitized: more, states: [s1, s2], unit: u1}",
				[]machines.Change{machines.Tagged("more", "s1")}, false},
			{"states recorded, another tagged", "{sanitized: more, states: [s2], unit: u1}, {sanitized: far1, states: [s1]}",
				[]machines.Change{machines.Tagged("more", "s1")}, false},
			{"states recorded, none tagged", "{sanitized: more, unit: u1}, {sanitized: far1, states: [s1, s2], unit: u2}",
				[]machines.Change{machines.Tagged("more", "s1")}, false},
			{"no state recorded, states tagged", "{sanitized: more, states: [s1], unit: u1}" + both, nil, true},
			{"the host's power changed over a capture that is not the primary", "{sanitized: more, unit: u1}, " +
				"{sanitized: far1, states: [s1, s2], unit: u2}", []machines.Change{machines.Moved("more")}, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				report, err := besides(CheckRoost(t.Context(), stage(t, c.entries, c.more...)))
				switch {
				case c.taken && err != nil:
					t.Errorf("CheckRoost = %v (%v), want it taken", err, report)
				case !c.taken && !refusedTags(err, set):
					t.Errorf("CheckRoost = %v, want the tags refused at %s", err, set)
				}
			})
		}
		t.Run("the unit a capture records is held to its entry's", func(t *testing.T) {
			// The second entry carries the other unit, so that no entry shows what the first does.
			entries := func(unit string) string {
				return "{sanitized: more, " + unit + "}, {sanitized: far1, states: [s1, s2], unit: u2}"
			}
			for _, c := range []struct {
				name, entries string
				recorded      string
				taken         bool
			}{
				{"recorded and tagged alike", entries("states: [s1], unit: u1"), "u1", true},
				{"recorded and tagged apart", entries("states: [s1], unit: u2x"), "u1", false},
				{"recorded, none tagged", entries("states: [s1]"), "u1", true},
				{"tagged, none recorded", entries("states: [s1], unit: u1"), "", true},
				{"recorded that is a prefix of the tag", entries("states: [s1], unit: u10"), "u1", false},
				{"tagged that is a prefix of the recorded", entries("states: [s1], unit: u1"), "u10", false},
			} {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					changes := []machines.Change{machines.Tagged("more", "s1")}
					if c.recorded != "" {
						changes = append(changes, machines.Unitted("more", c.recorded))
					}
					report, err := besides(CheckRoost(t.Context(), stage(t, c.entries, changes...)))
					switch {
					case c.taken && err != nil:
						t.Errorf("CheckRoost = %v (%v), want it taken", err, report)
					case !c.taken && !refusedTags(err, set):
						t.Errorf("CheckRoost = %v, want the tags refused at %s", err, set)
					}
				})
			}
		})
		t.Run("the host's power changed over the primary capture is taken, as it is without a list", func(t *testing.T) {
			dir := heldStage(t, "[{sanitized: stagecap}]", machines.Moved("stagecap"))
			if report, err := besides(CheckRoost(t.Context(), dir)); err != nil {
				t.Errorf("CheckRoost = %v (%v), want it taken", err, report)
			}
		})
	})
}
