// SPDX-License-Identifier: BSD-3-Clause

package roostcheck

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/admission"
)

const (
	listed  = "captures: [{machine: stage}]"
	pairSet = "platforms/pair/controllers/bmc/L1.yaml"
	pairOne = "captures: [{machine: pair, levels: {near: L1, far: L1}}]"
)

// switches gives the stage machine two switches that change nothing, so that it holds captures of its own with them on.
var switches = machines.Replace("machines/stage.yaml", "\nplatform: stage\n", "\nplatform: stage\nswitches: [alpha, beta]\n")

// declared writes the states of the stage tree, each with a word of what it is.
func declared(names ...string) machines.Change {
	var b strings.Builder
	b.WriteString("apiVersion: tyto/v1\nkind: States\nentries:\n")
	for _, n := range names {
		fmt.Fprintf(&b, "  %s: {what: a state}\n", n)
	}
	return machines.Write("platforms/stage/states.yaml", b.String())
}

// checkedOnly is what reading the roost as a check does before any start: its error, if the roost is refused.
func checkedOnly(t *testing.T, dir string) error {
	t.Helper()
	r, err := roostdir.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	_, err = r.Checked()
	return err
}

// shape is a roost that the check refuses with want, in a file whose path holds at, or takes when want is nil.
type shape struct {
	name string
	dir  func(t *testing.T) string
	want error
	at   string
}

func holds(t *testing.T, cases ...shape) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := checkedOnly(t, c.dir(t))
			switch {
			case c.want == nil && err != nil:
				t.Errorf("Checked = %v, want the roost taken", err)
			case c.want != nil && (!errors.Is(err, c.want) || !strings.Contains(err.Error(), c.at)):
				t.Errorf("Checked = %v, want %v at %s", err, c.want, c.at)
			}
		})
	}
}

// onStage is a case of the stage tree whose set lists captures as list.
func onStage(name, list string, want error, more ...machines.Change) shape {
	return shape{name, func(t *testing.T) string {
		return machines.Crafted(t,
			append([]machines.Change{machines.Replace(setOf("stage"), listed, "captures: "+list)}, more...)...)
	}, want, "bmc/L1"}
}

// inFile is c, refused in the file at.
func inFile(c shape, at string) shape {
	c.at = at
	return c
}

// onPair is a case of the pair tree whose BMC set lists captures as list.
func onPair(name, list string, want error, more ...machines.Change) shape {
	return shape{name, func(t *testing.T) string {
		return machines.Crafted(t, append([]machines.Change{machines.Replace(pairSet, pairOne, "captures: "+list)}, more...)...)
	}, want, "bmc/L1"}
}

func absent(n int) string {
	var b strings.Builder
	b.WriteString("[{machine: stage}")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, ", {sanitized: far%d, unit: u%d}", i, i)
	}
	return b.String() + "]"
}

func TestCapturesList(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-304", func(t *testing.T) {
		holds(t,
			onStage("one entry", "[{machine: stage}]", nil),
			onStage("the most entries", absent(15), nil),
			onStage("one entry more", absent(16), platform.ErrMalformed),
			onStage("no entry", "[]", platform.ErrMalformed),
			shape{"the old key", func(t *testing.T) string {
				return machines.Crafted(t, machines.Replace(setOf("stage"), listed, "capture: {machine: stage}"))
			}, platform.ErrMalformed, "bmc/L1"})
		t.Run("a list of the most entries is checked, its absent captures listed by their set", func(t *testing.T) {
			report, err := CheckRoost(machines.Crafted(t, machines.Replace(setOf("stage"), listed, "captures: "+absent(15))))
			if want := []string{setOf("stage") + " names a capture this checkout does not hold"}; err != nil ||
				strings.Join(report, "\n") != strings.Join(want, "\n") {
				t.Errorf("CheckRoost = %v, %v; want it taken, %v listed", report, err, want)
			}
		})
	})
}

func TestCaptureEntryShape(t *testing.T) {
	t.Parallel()
	var nine []string
	for i := 1; i <= 9; i++ {
		nine = append(nine, fmt.Sprintf("s%d", i))
	}
	one := func(name, entry string, want error, more ...machines.Change) shape {
		return onStage(name, "[{machine: stage}, {sanitized: far1, "+entry+"}]", want, more...)
	}
	t.Run("T-MODEL-305", func(t *testing.T) {
		holds(t,
			one("a well-formed entry", "hostPower: off, unit: u1, states: [s1]", nil, declared("s1")),
			one("switches of a sanitized capture", "on: [alpha]", platform.ErrMalformed),
			one("a power the entry states as the default", "hostPower: on", platform.ErrMalformed),
			one("a power that is no word", "hostPower: standby", platform.ErrMalformed),
			onStage("a power of a machine", "[{machine: stage, hostPower: off}]", platform.ErrMalformed),
			one("a unit with upper case", "unit: U1", platform.ErrMalformed),
			one("a unit that starts with a digit", "unit: 1u", platform.ErrMalformed),
			one("a unit of the most characters", "unit: a"+strings.Repeat("b", 31), nil),
			one("a unit of one character more", "unit: a"+strings.Repeat("b", 32), platform.ErrMalformed),
			onStage("eight states", "[{machine: stage}, {sanitized: far1, states: [s1, s2, s3, s4, s5, s6, s7, s8]}, "+
				"{sanitized: far2, states: [s9]}]", nil, declared(nine...)),
			one("nine states", "states: [s1, s2, s3, s4, s5, s6, s7, s8, s9]", platform.ErrMalformed, declared(nine...)),
			one("a state twice", "states: [s1, s1]", platform.ErrMalformed, declared("s1")),
			onStage("the same machine on a switch, untagged", "[{machine: stage}, {machine: stage, on: [alpha], unit: a}]", nil,
				switches))
	})
}

func TestCaptureTwice(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-306", func(t *testing.T) {
		holds(t,
			onStage("the same sanitized capture twice", "[{machine: stage}, {sanitized: far1, unit: a}, "+
				"{sanitized: far1, unit: b}]", platform.ErrMalformed),
			onStage("the same machine on the same switches in another order", "[{machine: stage, on: [alpha, beta]}, "+
				"{machine: stage, on: [beta, alpha], unit: b}]", platform.ErrMalformed, switches),
			onStage("the same machine on switches that differ", "[{machine: stage, on: [alpha]}, "+
				"{machine: stage, on: [beta], unit: b}, {machine: stage, unit: c}]", nil, switches),
			onStage("two sanitized captures", "[{machine: stage}, {sanitized: far1, unit: a}, {sanitized: far2, unit: b}]",
				nil))
		t.Run("the machine's entries on switches are started by the check", func(t *testing.T) {
			dir := machines.Crafted(t, switches, machines.Replace(setOf("stage"), listed,
				"captures: [{machine: stage}, {machine: stage, on: [alpha], unit: a}, {machine: stage, on: [beta], unit: b}]"))
			if report, err := CheckRoost(dir); err != nil || len(report) != 0 {
				t.Errorf("CheckRoost = %v, %v; want it taken in silence", report, err)
			}
		})
	})
}

func TestCaptureConditions(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-307", func(t *testing.T) {
		holds(t,
			onStage("equal conditions of a machine and a capture", "[{machine: stage}, {sanitized: far1}]", nil),
			onStage("equal conditions of two captures", "[{machine: stage}, {sanitized: far1, unit: u1}, "+
				"{sanitized: far2, unit: u1}]", platform.ErrMalformed),
			onStage("a power alone", "[{machine: stage}, {sanitized: far1, hostPower: off}]", nil),
			onStage("a unit alone", "[{machine: stage}, {sanitized: far1, unit: u1}]", nil),
			onStage("states alone", "[{machine: stage}, {sanitized: far1, states: [s1]}]", nil, declared("s1")),
			onStage("states that are one set in two orders", "[{machine: stage}, {sanitized: far1, states: [s1, s2]}, "+
				"{sanitized: far2, states: [s2, s1]}]", platform.ErrMalformed, declared("s1", "s2")),
			onStage("states that differ in one", "[{machine: stage}, {sanitized: far1, states: [s1, s2]}, "+
				"{sanitized: far2, states: [s1]}]", nil, declared("s1", "s2")),
			onPair("levels alone", "[{machine: pair, levels: {near: L1, far: L1}}, {sanitized: far1, levels: {near: L1}}]", nil),
			onPair("the same levels of a machine and a capture", "[{machine: pair, levels: {near: L1, far: L1}}, "+
				"{sanitized: far1, levels: {near: L1, far: L1}}]", nil),
			onPair("the same levels and another unit", "[{machine: pair, levels: {near: L1, far: L1}}, "+
				"{sanitized: far1, levels: {near: L1, far: L1}, unit: u1}]", nil))
	})
}

func TestCaptureStates(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-308", func(t *testing.T) {
		const states = "platforms/stage/states.yaml"
		named := "[{machine: stage}, {sanitized: far1, states: [s1]}]"
		holds(t,
			onStage("a state declared and named", named, nil, declared("s1")),
			onStage("a state named and not declared", named, platform.ErrReference),
			inFile(onStage("a state declared and named by none", "[{machine: stage}]", roostdir.ErrUnusedState, declared("s1")),
				states),
			inFile(onStage("a state declared among those named", named, roostdir.ErrUnusedState, declared("s1", "s2")), states),
			inFile(onStage("a state that is no id", "[{machine: stage}, {sanitized: far1, states: [Bad_Name]}]",
				platform.ErrMalformed, declared("Bad_Name")), "states.yaml"),
			inFile(onStage("a file with a member it has not", "[{machine: stage}, {sanitized: far1, states: [s1]}]",
				platform.ErrMalformed, machines.Write(states, "apiVersion: tyto/v1\nkind: States\nentries:\n"+
					"  s1: {what: a state, because: none}\n")), "states.yaml"),
			inFile(onStage("a file of another kind", "[{machine: stage}]", platform.ErrVersion,
				machines.Write(states, "apiVersion: tyto/v1\nkind: Divergences\nentries: {}\n")), "states.yaml"))
	})
}

// farTwo gives the pair tree's far controller a second level that no bundle takes, and what a bundle that takes it needs.
var farTwo = []machines.Change{
	machines.Replace("platforms/pair/topology.yaml", "far: {exposed: [], levels: [L1]}", "far: {exposed: [], levels: [L1, L2]}"),
	machines.Write("platforms/pair/controllers/far/L2.yaml", "apiVersion: tyto/v1\nkind: ControllerSet\ntemplatesFrom: far/L1\n"),
}

var thirdBundle = machines.Write("platforms/pair/bundles/b3.yaml", "apiVersion: tyto/v1\nkind: Bundle\n"+
	"controllers: {bmc: L1, near: L1, far: L2}\ncomponents: {bmc.image: PAIR-ALPHA-STD-L1.img, relay-controller.fw: \"2.0\"}\n")

func TestCaptureReachable(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-309", func(t *testing.T) {
		farL2 := "[{machine: pair, levels: {near: L1, far: L1}}, {sanitized: far1, levels: {far: L2}, unit: u1}]"
		unreached := func(name, list string, want error, more ...machines.Change) shape {
			s := onPair(name, list, want, append(slicesOf(farTwo), more...)...)
			s.at = "platforms/pair"
			return s
		}
		holds(t,
			unreached("an entry no bundle agrees with", farL2, roostdir.ErrUnreachable),
			unreached("the same entry, a bundle that agrees", farL2, nil, thirdBundle),
			unreached("a primary no bundle agrees with", pairOne[len("captures: "):], roostdir.ErrUnreachable,
				machines.Replace("platforms/pair/bundles/b1.yaml", "far: L1", "far: L2")),
			unreached("the same primary, a bundle that agrees", pairOne[len("captures: "):], nil, thirdBundle))
	})
}

func slicesOf(c []machines.Change) []machines.Change { return append([]machines.Change(nil), c...) }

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
				report, err := CheckRoost(machines.Crafted(t, bootOff, machines.Captured("boot", "bootoff", "plain"),
					machines.Replace(bootSet, "captures: [{machine: boot}]", "captures: "+c.listed)))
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
				report, err := CheckRoost(machines.Crafted(t, twoPowers(c.entry)...))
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
				report, err := CheckRoost(machines.Crafted(t, twoPowers(c.entry, unbound)...))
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
			_, err := CheckRoost(heldStage(t, "[{sanitized: stagecap}, {sanitized: junk, unit: u1}]",
				machines.Write("captures/sanitized/junk/capture.json", "{}\n")))
			if !refusedAs(err, admission.KindCapture) || !strings.HasPrefix(err.Error(), set+" is refused") {
				t.Errorf("CheckRoost = %v, want the capture refused at %s", err, set)
			}
		})
		t.Run("an entry the checkout does not hold is listed, and the rest is checked", func(t *testing.T) {
			report, err := CheckRoost(heldStage(t, "[{sanitized: stagecap}, {sanitized: gone, unit: u1}]"))
			if want := set + " names a capture this checkout does not hold"; err != nil || len(report) != 1 || report[0] != want {
				t.Errorf("CheckRoost = %v, %v; want it taken, %q listed", report, err, want)
			}
		})
		t.Run("an entry is admitted at a bundle that takes its templates from the set that lists it", func(t *testing.T) {
			// The tree's first bundle runs the level-1 set, whose key a capture of the level-2 image does not show.
			report, err := CheckRoost(machines.Crafted(t,
				machines.Replace("machines/levels.yaml", "switches: [l2]", "switches: [l2, extra]"),
				machines.Replace("platforms/levels/controllers/bmc/L2.yaml", "captures: [{machine: levels, on: [l2]}]",
					"captures: [{machine: levels, on: [l2]}, {machine: levels, on: [l2, extra], unit: u1}]")))
			if err != nil || len(report) != 0 {
				t.Errorf("CheckRoost = %v, %v; want it taken in silence", report, err)
			}
		})
		t.Run("an entry that is held is taken in silence", func(t *testing.T) {
			report, err := CheckRoost(heldStage(t, "[{sanitized: stagecap}, {sanitized: more, unit: u1}]",
				machines.Captured("stage", "more", "plain")))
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
				report, err := CheckRoost(stage(t, c.entries, c.more...))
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
					report, err := CheckRoost(stage(t, c.entries, changes...))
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
			if report, err := CheckRoost(heldStage(t, "[{sanitized: stagecap}]", machines.Moved("stagecap"))); err != nil {
				t.Errorf("CheckRoost = %v (%v), want it taken", err, report)
			}
		})
	})
}
