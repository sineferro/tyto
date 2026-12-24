// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/characterize"
	"github.com/sineferro/roost/testing/authortest"
	"github.com/sineferro/roost/testing/machines"
)

// relayAt are the changes that give the relay machine the BMC image of level and the system model.
func relayAt(level, model string) []machines.Change {
	return []machines.Change{
		machines.Replace("machines/relay.yaml", "Version: RLY-ALPHA-STD-L1.img", "Version: RLY-ALPHA-STD-"+level+".img"),
		machines.Replace("machines/relay.yaml", "Model: SYN-SYS-1", "Model: "+model),
	}
}

// leveled is a roost whose tree scaf is scaffolded from the capture first of the relay machine at L1 of model SYN-SYS-1,
// with each tree more names scaffolded from a capture of the model it gives at L1, and cap, of the model and level given,
// with the changes.
func leveled(t *testing.T, level, model string, more map[string]string, changes ...machines.Change) string {
	t.Helper()
	dir := authortest.Empty(t)
	trees := map[string]string{"scaf": "SYN-SYS-1"}
	for tree, m := range more {
		trees[tree] = m
	}
	for tree, m := range trees {
		authortest.Probed(t, dir, machines.Crafted(t, relayAt("L1", m)...), "relay", tree+"cap")
		if _, err := scaffold(t.Context(),
			characterize.Request{Roost: dir, Capture: tree + "cap", Platform: tree}); err != nil {
			t.Fatalf("Scaffold %s = %v", tree, err)
		}
	}
	authortest.Probed(t, dir, machines.Crafted(t, append(relayAt(level, model), changes...)...), "relay", "cap")
	return dir
}

// machineTree scaffolds the tree other in the roost at dir from a capture of the relay machine at level of model, with
// the machine othermach made of it, and leaves its set listing the machine alone.
func machineTree(t *testing.T, dir, level, model string) {
	t.Helper()
	authortest.Probed(t, dir, machines.Crafted(t, relayAt(level, model)...), "relay", "othercap")
	if _, err := scaffold(t.Context(),
		characterize.Request{Roost: dir, Capture: "othercap", Platform: "other", Machine: "othermach"}); err != nil {
		t.Fatalf("Scaffold = %v", err)
	}
	other := "platforms/other/controllers/bmc/" + level + ".yaml"
	listed := regexp.MustCompile(`(?m)^  - sanitized: othercap\n(    .*\n)*`)
	writeFile(t, dir, other, listed.ReplaceAllString(string(readFile(t, dir, other)), ""))
	data := string(readFile(t, dir, other))
	if strings.Contains(data, "sanitized:") || !strings.Contains(data, "othermach") {
		t.Fatalf("the set of the other tree lists:\n%s\nwant its machine alone", data)
	}
}

// A capture whose model has a tree, at a level of its BMC the tree has no set of, is proposed into that tree as a further
// level set: the set, keyed by its image and listing it, the level in the topology, and a bundle at it with each relay
// at the level the capture shows; what is applied the check takes, and the capture is untagged no more. It is never
// proposed into a tree, or a set, of another model.
func TestLevelSet(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-105", func(t *testing.T) {
		const (
			set        = "platforms/scaf/controllers/bmc/L2.yaml"
			components = "state the bundle's components by hand: the version each firmware's slot holds at this level, " +
				"for a node to follow its firmware to the bundle"
		)
		t.Run("a capture at a new level is proposed into its model's tree as a level set, which the check takes",
			func(t *testing.T) {
				dir := leveled(t, "L2", "SYN-SYS-1", nil)
				fs := of(fragments(t, proposals(t, dir)), characterize.Untagged)
				byFile := map[string]fragment{}
				for _, f := range fs {
					byFile[f.File] = f
				}
				s, topo, b := byFile[set], byFile["platforms/scaf/topology.yaml"], byFile["platforms/scaf/bundles/b2.yaml"]
				switch {
				case len(fs) != 3:
					t.Fatalf("proposed %+v, want the set, the level and the bundle", fs)
				case s.Mode != "create" || !strings.Contains(s.YAML, "version: L2") ||
					!strings.Contains(s.YAML, "- sanitized: cap\n") || len(s.Judgements) != 0:
					t.Errorf("the set is %+v, want it made, keyed at L2, listing cap", s)
				case topo.At != "/controllers/bmc/levels" || strings.TrimSpace(topo.YAML) != "[L2]":
					t.Errorf("the topology's fragment is %+v, want L2 added to the BMC's levels", topo)
				case b.Mode != "create" || !strings.Contains(b.YAML, "bmc: L2\n") || !strings.Contains(b.YAML, "satellite: L1\n"):
					t.Errorf("the bundle is %+v, want the BMC at L2 and the relay at the level cap shows", b)
				case strings.Contains(b.YAML, "components") || !slices.Equal(b.Judgements, []string{components}):
					t.Errorf("the bundle is %+v, want no components, which a judgement asks for", b)
				}
				settles(t, dir, "cap")
				if got := gapsOf(t, dir, characterize.Untagged); len(got) != 0 {
					t.Errorf("gaps %v left with the level set in", got)
				}
			})
		t.Run("a second capture at the level is judged in a run, as the first proposes the set", func(t *testing.T) {
			dir := leveled(t, "L2", "SYN-SYS-1", nil)
			authortest.Probed(t, dir, machines.Crafted(t, relayAt("L2", "SYN-SYS-1")...), "relay", "cap2")
			all, err := propose(characterize.Request{Roost: dir})
			if err != nil {
				t.Fatal(err)
			}
			by := map[string][]fragment{}
			for _, a := range all {
				by[a.Capture] = of(fragments(t, a.Text()), characterize.Untagged)
			}
			second := by["cap2"]
			if !slices.ContainsFunc(by["cap"], func(f fragment) bool { return f.File == set && f.Mode == "create" }) ||
				len(second) != 1 || !slices.Equal(second[0].Judgements,
				[]string{"another capture of the run proposes the level set: propose again once it is in"}) {
				t.Errorf("proposed %+v, then %+v; want the set, then the second judged", by["cap"], second)
			}
		})
		t.Run("a capture of the host off is listed off, and the check takes it", func(t *testing.T) {
			// The relay's board follows the host, and its boot progress stays as the last boot left it.
			dir := leveled(t, "L2", "SYN-SYS-1", nil,
				machines.Replace("machines/relay.yaml", "PowerState: \"On\"\n      BootProgress",
					"PowerState: \"Off\"\n      BootProgress"),
				machines.Replace("machines/relay.yaml", "Name: Board_0\n      PowerState: \"On\"",
					"Name: Board_0\n      PowerState: \"Off\""))
			fs := of(fragments(t, proposals(t, dir)), characterize.Untagged)
			if !slices.ContainsFunc(fs, func(f fragment) bool {
				return f.File == set && strings.Contains(f.YAML, "hostPower: \"off\"\n")
			}) {
				t.Errorf("proposed %+v, want the set listing cap with its host off", fs)
			}
			settles(t, dir, "cap")
		})
		for name, c := range map[string]struct {
			model string
			more  map[string]string
		}{
			"a capture of another model is proposed into no tree of the first": {"SYN-SYS-2", nil},
			"a capture of a model one tree shows is proposed into no other's": {"SYN-SYS-2",
				map[string]string{"other": "SYN-SYS-2"}},
		} {
			t.Run(name, func(t *testing.T) {
				dir := leveled(t, "L2", c.model, c.more)
				fs := of(fragments(t, proposals(t, dir)), characterize.Untagged)
				if slices.ContainsFunc(fs, func(f fragment) bool { return strings.HasPrefix(f.File, "platforms/scaf/") }) {
					t.Errorf("proposed %+v, want nothing in the tree of SYN-SYS-1", fs)
				}
				if len(c.more) > 0 && !slices.ContainsFunc(fs, func(f fragment) bool {
					return f.File == "platforms/other/controllers/bmc/L2.yaml" && f.Mode == "create"
				}) {
					t.Errorf("proposed %+v, want the level set in the tree of its model", fs)
				}
			})
		}
		for _, c := range []struct {
			name, why string
			more      map[string]string
			changes   []machines.Change
			state     string
		}{
			{"a capture whose model several trees show, named in order", "the trees a1, b2, c3, d4, scaf, twin show the " +
				"capture's model, and none holds a set at its level: list it in the tree of its own platform by hand",
				map[string]string{"twin": "SYN-SYS-1", "d4": "SYN-SYS-1", "b2": "SYN-SYS-1", "c3": "SYN-SYS-1",
					"a1": "SYN-SYS-1"}, nil, ""},
			{"a capture whose relay is at a level the tree holds no set of", "the capture shows the relay satellite at a " +
				"level the tree holds no set of: list it by hand", nil,
				[]machines.Change{machines.Replace("machines/relay.yaml", "FirmwareVersion: SAT-L1}",
					"FirmwareVersion: SAT-L2}")}, ""},
			{"a capture the rows of its relay's set do not bind", "the capture listed would be refused, at " +
				"platforms/scaf/bundles/b2.yaml: the platform cannot model the capture: row 0 of " +
				"controllers/satellite/L1.yaml matches no captured place: list it by hand once the tree models it", nil,
				[]machines.Change{machines.Replace("machines/relay.yaml", "      Name: Board_0\n      PowerState: \"On\"\n",
					"      Name: Board_0\n")}, ""},
			{"a capture of a state the tree does not declare", "the tree refuses the entry: platform: " +
				"controllers/bmc/L2.yaml names something that does not exist: /captures/0/states/0: a state that states.yaml " +
				"does not declare", nil, nil, "warm"},
		} {
			t.Run(c.name+" is judged, and proposed into no tree", func(t *testing.T) {
				dir := leveled(t, "L2", "SYN-SYS-1", c.more, c.changes...)
				if c.state != "" {
					authortest.Tag(t, dir, "cap", c.state)
				}
				fs := of(fragments(t, proposals(t, dir)), characterize.Untagged)
				if len(fs) != 1 || fs[0].YAML != "" || !slices.Equal(fs[0].Judgements, []string{c.why}) {
					t.Errorf("proposed %+v, want no value and the judgement %q", fs, c.why)
				}
			})
		}
		t.Run("a capture is proposed into no set whose machine shows another model", func(t *testing.T) {
			dir := leveled(t, "L2", "SYN-SYS-1", nil)
			machineTree(t, dir, "L1", "SYN-SYS-2")
			fs := of(fragments(t, proposals(t, dir)), characterize.Untagged)
			if slices.ContainsFunc(fs, func(f fragment) bool { return strings.HasPrefix(f.File, "platforms/other/") }) ||
				!slices.ContainsFunc(fs, func(f fragment) bool { return f.File == set && f.Mode == "create" }) {
				t.Errorf("proposed %+v, want the level set in scaf alone, none in the tree of the machine of SYN-SYS-2", fs)
			}
		})
		t.Run("a set of a machine of another model at the capture's image says the level set lists it instead",
			func(t *testing.T) {
				dir := leveled(t, "L2", "SYN-SYS-1", nil)
				machineTree(t, dir, "L2", "SYN-SYS-2")
				fs := fragments(t, proposals(t, dir))
				const why = "the set lists a machine and no capture, so roost compare holds what it binds to the machine, " +
					"not to a capture: the capture's untagged proposal lists it in " + set + " instead"
				unlinked := of(fs, characterize.Unlinked)
				if len(unlinked) != 1 || !slices.Equal(unlinked[0].Judgements, []string{why}) {
					t.Errorf("unlinked %+v, want the judgement %q", unlinked, why)
				}
				if got := of(fs, characterize.Untagged); len(got) != 3 ||
					!slices.ContainsFunc(got, func(f fragment) bool { return f.File == set && f.Mode == "create" }) {
					t.Errorf("untagged %+v, want the level set, its level and its bundle", got)
				}
			})
	})
}

// A level set binds the measures of its capture, as any set does: a measure the set of another level of the BMC binds
// in a row of its own place is bound to the signal that row names, with no second signal, and one a row of a pattern
// binds there is judged, for its row to be written by hand. The relay's counters, which no row binds, are proposed as
// for any capture.
func TestLevelSetMeasures(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-114", func(t *testing.T) {
		const (
			set  = "platforms/scaf/controllers/bmc/L2.yaml"
			l1   = "platforms/scaf/controllers/bmc/L1.yaml"
			fans = "/redfish/v1/Chassis/1/Thermal#/Fans/0/Reading"
			why  = "a row of a pattern binds the place in the set of another level of the controller: bind it in this " +
				"set by hand, to the signal that row names"
		)
		for _, pattern := range []bool{false, true} {
			t.Run(map[bool]string{false: "rows of one place", true: "a row of a pattern"}[pattern], func(t *testing.T) {
				dir := leveled(t, "L2", "SYN-SYS-1", nil)
				if pattern {
					data := strings.Replace(string(readFile(t, dir, l1)), "\""+fans+"\"",
						"\"/redfish/v1/Chassis/1/Thermal#/Fans/{i}/Reading\"", 1)
					writeFile(t, dir, l1, strings.Replace(data, "\"q:chassis.chassis-1-thermal-fans-0-reading\"",
						"\"q:chassis.chassis-1-thermal-fans-{i}-reading\"", 1))
				}
				sources := string(readFile(t, dir, l1))
				text := proposals(t, dir)
				rows, judged := 0, false
				for _, f := range fragments(t, text) {
					switch {
					case f.Class != "quantity":
					case f.YAML != "" && f.File == set && f.At == "/stated":
						_, src, _ := strings.Cut(f.YAML, "source: ")
						src, _, _ = strings.Cut(src, "\n")
						shared := src != "" && strings.Contains(sources, "source: "+src+"\n")
						if !shared || pattern && strings.Contains(f.YAML, fans) {
							t.Errorf("proposed %+v, want the row to share the signal of the BMC's set at L1", f)
						}
						rows++
					case f.YAML != "" && strings.HasSuffix(f.At, "-2"):
						t.Errorf("proposed %+v, want no second signal", f)
					case slices.Contains(f.Judgements, why):
						judged = true
					}
				}
				if want := map[bool]int{false: 6, true: 5}[pattern]; rows != want || judged != pattern {
					t.Fatalf("%d rows proposed, judged %v; want %d, and the pattern's place judged: %v", rows, judged,
						want, pattern)
				}
				applied(t, dir, text)
				if code, said := check(t, dir); code != 0 {
					t.Fatalf("roost check exited %d: %s", code, said)
				}
				if got := gapsOf(t, dir, "quantity"); len(got) != map[bool]int{false: 0, true: 1}[pattern] ||
					pattern && !strings.Contains(got[0], fans) {
					t.Errorf("gaps %v left, want only the pattern's place, where it binds one: %v", got, pattern)
				}
			})
		}
	})
}

// relayRowsInBMC is a roost whose tree scaf is scaffolded from the relay machine's capture scafcap, its relay's measures
// bound, as a tree scaffolded before they went in the relay's set binds them, in the BMC's set; and second, a capture at
// a new level whose bundle selects the relay's set too.
func relayRowsInBMC(t *testing.T, second string) string {
	t.Helper()
	const sat, bmc = "platforms/scaf/controllers/satellite/L1.yaml", "platforms/scaf/controllers/bmc/L1.yaml"
	dir := authortest.Empty(t)
	authortest.Probed(t, dir, machines.Crafted(t, append(relayAt("L1", "SYN-SYS-1"),
		authortest.RelaySensors(5)...)...), "relay", "scafcap")
	if _, err := scaffold(t.Context(), characterize.Request{Roost: dir, Capture: "scafcap", Platform: "scaf"}); err != nil {
		t.Fatalf("Scaffold = %v", err)
	}
	all, err := propose(characterize.Request{Roost: dir, Capture: "scafcap"})
	if err != nil {
		t.Fatalf("Propose = %v", err)
	}
	applied(t, dir, all[0].Text())
	rows := string(readFile(t, dir, sat))
	at := strings.Index(rows, "  - at: \"/redfish/v1/Systems/Board_0/")
	if at < 0 {
		t.Fatalf("the relay's set binds none of its measures:\n%s", rows)
	}
	writeFile(t, dir, sat, rows[:at])
	writeFile(t, dir, bmc, string(readFile(t, dir, bmc))+rows[at:])
	if code, said := check(t, dir); code != 0 {
		t.Fatalf("roost check exited %d: %s", code, said)
	}
	authortest.Probed(t, dir, machines.Crafted(t, append(relayAt("L2", "SYN-SYS-1"),
		authortest.RelaySensors(5)...)...), "relay", second)
	return dir
}

// A capture placed as a level set binds a measure of the relay whose set another bundle selects, where a set of that
// bundle the level set's does not select binds the place, in the level set, sharing that row's signal: a row in the
// relay's set would bind the place twice where a check starts the other bundle. So it is whether the capture is placed
// and its measures bound in one run, or placed in one and its measures proposed in the next.
func TestLevelSetBesideBundle(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-122", func(t *testing.T) {
		const (
			set    = "platforms/scaf/controllers/bmc/L2.yaml"
			shares = "a set of another bundle that selects platforms/scaf/controllers/satellite/L1.yaml binds the " +
				"place to the signal, which this row shares in the set that lists the capture"
		)
		for _, rounds := range []string{"one run", "placed, then its measures"} {
			t.Run(rounds, func(t *testing.T) {
				dir := relayRowsInBMC(t, "cap")
				if rounds != "one run" {
					var placed []authortest.Fragment
					for _, f := range of(fragments(t, proposals(t, dir)), characterize.Untagged) {
						placed = append(placed, authortest.Fragment{File: f.File, At: f.At, Mode: f.Mode, YAML: f.YAML})
					}
					authortest.Apply(t, dir, placed)
					if code, said := check(t, dir); code != 0 {
						t.Fatalf("roost check exited %d on the placement: %s", code, said)
					}
				}
				text := proposals(t, dir)
				rows := 0
				for _, f := range fragments(t, text) {
					switch {
					case f.Class != "quantity":
					case f.File == set && f.At == "/stated" && strings.Contains(f.YAML, "/Systems/Board_0/"):
						rows++
						if !slices.Equal(f.Judgements, []string{shares}) {
							t.Errorf("the row %+v is judged %q, want %q", f, f.Judgements, shares)
						}
					case f.YAML != "" && strings.Contains(f.File, "/satellite/"), strings.HasSuffix(f.At, "-2"):
						t.Errorf("proposed %+v, want no row in the relay's set and no second signal", f)
					}
				}
				if rows == 0 {
					t.Errorf("no row of the relay's measures proposed in %s", set)
				}
				applied(t, dir, text)
				if code, said := check(t, dir); code != 0 {
					t.Fatalf("roost check exited %d: %s", code, said)
				}
				if got := gapsOf(t, dir, "quantity"); len(got) != 0 {
					t.Errorf("gaps %v left", got)
				}
			})
		}
	})
}

// relayUnboundBeside is a roost whose tree scaf is scaffolded from the relay machine's capture scafcap, its relay's
// sensors bound by no row, and second, a capture at a new level placed in its own level set, its bundle selecting the
// relay's set too: in a run, scafcap and second each bind the sensors in the set the two bundles share.
func relayUnboundBeside(t *testing.T, second string) string {
	t.Helper()
	const sat = "platforms/scaf/controllers/satellite/L1.yaml"
	dir := authortest.Empty(t)
	authortest.Probed(t, dir, machines.Crafted(t, append(relayAt("L1", "SYN-SYS-1"),
		authortest.RelaySensors(5)...)...), "relay", "scafcap")
	if _, err := scaffold(t.Context(), characterize.Request{Roost: dir, Capture: "scafcap", Platform: "scaf"}); err != nil {
		t.Fatalf("Scaffold = %v", err)
	}
	all, err := propose(characterize.Request{Roost: dir, Capture: "scafcap"})
	if err != nil {
		t.Fatalf("Propose = %v", err)
	}
	applied(t, dir, all[0].Text())
	sensors := regexp.MustCompile(`(?m)^  - at: "[^"]*Relay_Temperature_Sensor[^"]*"\n(    .*\n)*`)
	rows := string(readFile(t, dir, sat))
	if !sensors.MatchString(rows) {
		t.Fatalf("the relay's set binds none of its sensors:\n%s", rows)
	}
	writeFile(t, dir, sat, sensors.ReplaceAllString(rows, ""))
	authortest.Probed(t, dir, machines.Crafted(t, append(relayAt("L2", "SYN-SYS-1"),
		authortest.RelaySensors(5)...)...), "relay", second)
	placed := of(proposalsFor(t, dir, second), characterize.Untagged)
	var fs []authortest.Fragment
	for _, f := range placed {
		fs = append(fs, authortest.Fragment{File: f.File, At: f.At, Mode: f.Mode, YAML: f.YAML})
	}
	authortest.Apply(t, dir, fs)
	if code, said := check(t, dir); code != 0 {
		t.Fatalf("roost check exited %d on the placement: %s", code, said)
	}
	return dir
}
