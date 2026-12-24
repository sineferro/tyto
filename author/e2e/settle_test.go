// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/author"
	"github.com/sineferro/tyto/author/authortest"
)

// settles applies everything gaps --propose prints for each capture named, round after round until a round writes
// nothing, and holds that roost check takes the roost after every round.
func settles(t *testing.T, dir string, captures ...string) {
	t.Helper()
	before := gapCount(t, dir)
	for round := range 4 {
		wrote := false
		for _, c := range captures {
			all, err := author.Propose(author.Request{Roost: dir, Capture: c})
			if err != nil {
				t.Fatalf("round %d: Propose %s = %v", round, c, err)
			}
			for _, f := range fragments(t, all[0].Text()) {
				wrote = wrote || f.yaml != ""
			}
			applied(t, dir, all[0].Text())
		}
		if code, said := check(t, dir); code != 0 {
			t.Fatalf("round %d: roost check exited %d on what propose wrote: %s", round, code, said)
		}
		if !wrote {
			settledFrom(t, dir, round, before)
			return
		}
	}
	t.Fatal("propose still writes after four rounds")
}

// gapCount is the gaps of every capture of the roost at dir, counted.
func gapCount(t *testing.T, dir string) int {
	t.Helper()
	all, err := author.Find(author.Request{Roost: dir})
	if err != nil {
		t.Fatalf("Find = %v", err)
	}
	n := 0
	for _, gs := range all {
		for _, g := range gs.Gaps {
			n += g.Count
		}
	}
	return n
}

// settledFrom fails where propose settled the roost at dir in round 0, writing nothing, or left as many gaps as the
// before it was given.
func settledFrom(t *testing.T, dir string, round, before int) {
	t.Helper()
	if after := gapCount(t, dir); round == 0 || after >= before {
		t.Fatalf("settled in round %d from %d gaps to %d, want something proposed and taken", round, before, after)
	}
}

// The judgements of a measure whose row a check would refuse.
const (
	overRows = "what is counted here would take the stated rows of a bundle that selects the set past the bound they " +
		"are read within, so none of it is proposed: bind the places with a pattern, one row for many"
	unserved = "a capture the set's bundles start shows no such place, and a stated row must match one in each: bind " +
		"the places with a pattern each capture matches, or by hand"
)

// judged is the count of the one fragment at set that judges why, and the rows fs proposes in set.
func judged(t *testing.T, fs []fragment, set, why string) (count, rows int) {
	t.Helper()
	n := 0
	for _, f := range of(fs, author.Quantity) {
		switch {
		case f.file == set && slices.Equal(f.judgements, []string{why}) && f.yaml == "":
			count, n = f.count, n+1
		case f.file == set && f.at == "/stated" && f.yaml != "":
			rows++
		}
	}
	if n > 1 {
		t.Errorf("%d fragments judge %q, want them counted in one", n, why)
	}
	return count, rows
}

// placedBeside is a roost whose tree scaf is scaffolded from the capture first of the plain machine of model S1, which
// firsts makes of it, and cap, which changes make of it, of the same model with its host off, which the tree takes beside
// first.
func placedBeside(t *testing.T, firsts []machines.Change, changes ...machines.Change) string {
	t.Helper()
	model := machines.Replace("machines/plain.yaml", "      Name: System\n", "      Name: System\n      Model: S1\n")
	dir := authortest.Empty(t)
	authortest.Probed(t, dir, machines.Crafted(t, append(firsts, model)...), "plain", "first")
	if _, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "first", Platform: "scaf"}); err != nil {
		t.Fatalf("Scaffold = %v", err)
	}
	authortest.CaptureOf(t, dir, machines.Crafted(t, append(changes, powerOf("Off"), model)...), "plain", "cap")
	return dir
}

// What propose writes, roost check takes: across measures past those a scaffold binds, resources that show none, a capture
// beside its tree's primary that shows measures the primary does not, a relay's measures, thousands of them, a relay
// dark, a level set whose relay's set another bundle selects and binds in another set, counters, readings that are no
// number, and two trees that name one capture.
func TestProposeSettles(t *testing.T) {
	t.Run("T-ROOST-103", func(t *testing.T) {
		for _, c := range []struct {
			name     string
			dir      func(t *testing.T) string
			captures []string
		}{
			{"more measures than a scaffold binds, beside resources that show none", func(t *testing.T) string {
				return scaffoldProbed(t, "plain", append(authortest.Sensors(bindable(t)+6), authortest.Endpoints(12)...)...)
			}, []string{"cap"}},
			{"a capture beside the primary that shows measures the primary does not", func(t *testing.T) string {
				return placedBeside(t, nil, authortest.Sensors(5)...)
			}, []string{"cap"}},
			{"a relay's measures", func(t *testing.T) string { return scaffoldProbed(t, "relay") }, []string{"cap"}},
			{"a capture whose relay is dark, beside its tree's", func(t *testing.T) string {
				dir := authortest.Empty(t)
				authortest.Probed(t, dir, "", "relay", "first")
				if _, err := author.Scaffold(t.Context(),
					author.Request{Roost: dir, Capture: "first", Platform: "scaf"}); err != nil {
					t.Fatalf("Scaffold = %v", err)
				}
				authortest.CaptureOff(t, dir, machines.Own(t), "relay", "cap")
				return dir
			}, []string{"first", "cap"}},
			{"a level set whose relay's set another bundle selects, binding the relay's measures in a set of its own",
				func(t *testing.T) string { return relayRowsInBMC(t, "cap") }, []string{"cap"}},
			{"two levels whose bundles share a relay's set that binds none of its sensors", func(t *testing.T) string {
				return relayUnboundBeside(t, "zcap")
			}, []string{"scafcap", "zcap"}},
			{"counters", func(t *testing.T) string { return scaffoldProbed(t, "counted") }, []string{"cap"}},
			{"readings that are no number", func(t *testing.T) string {
				return scaffoldProbed(t, "plain", append(authortest.Sensors(3),
					machines.Replace("machines/plain.yaml", "Reading: 21.5", `Reading: "N/A"`))...)
			}, []string{"cap"}},
			{"two trees that name one capture", func(t *testing.T) string {
				dir := scaffoldProbed(t, "plain", authortest.Sensors(5)...)
				if _, err := author.Scaffold(t.Context(),
					author.Request{Roost: dir, Capture: "cap", Platform: "twin"}); err != nil {
					t.Fatalf("Scaffold = %v", err)
				}
				return dir
			}, []string{"cap"}},
		} {
			t.Run(c.name, func(t *testing.T) {
				dir := c.dir(t)
				if _, err := os.Stat(filepath.Join(dir, "platforms")); err != nil {
					t.Fatal(err)
				}
				settles(t, dir, c.captures...)
			})
		}
	})
}

// proposalsFor are the fragments propose makes for the capture named of the roost at dir.
func proposalsFor(t *testing.T, dir, capture string) []fragment {
	t.Helper()
	all, err := author.Propose(author.Request{Roost: dir, Capture: capture})
	if err != nil {
		t.Fatalf("Propose %s = %v", capture, err)
	}
	return fragments(t, all[0].Text())
}

// A measure whose row a check would refuse is judged, counted at its set, and not proposed: past the stated rows a bundle
// holds, or at a place a capture its bundles start does not show. A measure every such capture shows is proposed, and so
// is one of a relay a capture shows dark, whose set's rows its start skips.
func TestProposeWithholds(t *testing.T) {
	t.Run("T-ROOST-104", func(t *testing.T) {
		const (
			set      = "platforms/scaf/controllers/bmc/L1.yaml"
			relaySet = "platforms/scaf/controllers/satellite/L1.yaml"
		)
		t.Run("a measure a capture its tree starts does not show is judged, not proposed", func(t *testing.T) {
			dir := placedBeside(t, nil, authortest.Sensors(5)...)
			applied(t, dir, proposals(t, dir))
			if count, rows := judged(t, proposalsFor(t, dir, "cap"), set, unserved); count != 5 || rows != 0 {
				t.Errorf("%d judged and %d proposed, want the 5 judged", count, rows)
			}
		})
		t.Run("a measure of the primary a capture listed beside it does not show is judged too", func(t *testing.T) {
			// The scaffold binds the first n measures of first, which cap shows, and cap shows none of the rest.
			n := bindable(t)
			dir := placedBeside(t, authortest.Sensors(n+6), authortest.Sensors(n)...)
			applied(t, dir, proposals(t, dir))
			if !strings.Contains(string(readFile(t, dir, set)), "sanitized: cap") {
				t.Fatal("cap is not listed beside first")
			}
			if count, rows := judged(t, proposalsFor(t, dir, "first"), set, unserved); count != 6 || rows != 0 {
				t.Errorf("%d judged and %d proposed, want the 6 judged", count, rows)
			}
		})
		t.Run("a measure each capture its tree starts shows is proposed", func(t *testing.T) {
			// The scaffold binds the first n measures of first, so both show the rest unbound, and cap, listed by
			// the run, proposes their rows.
			n := bindable(t)
			dir := placedBeside(t, authortest.Sensors(n+6), authortest.Sensors(n+6)...)
			if count, rows := judged(t, proposalsFor(t, dir, "cap"), set, unserved); count != 0 || rows == 0 {
				t.Errorf("%d judged and %d proposed, want rows and no judgement", count, rows)
			}
		})
		t.Run("a relay's measure is proposed beside a capture that shows the relay dark", func(t *testing.T) {
			dir := authortest.Empty(t)
			authortest.Probed(t, dir, "", "relay", "first")
			if _, err := author.Scaffold(t.Context(),
				author.Request{Roost: dir, Capture: "first", Platform: "scaf"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			authortest.CaptureOff(t, dir, machines.Own(t), "relay", "cap")
			applied(t, dir, proposals(t, dir))
			fs := of(proposalsFor(t, dir, "first"), author.Quantity)
			if !slices.ContainsFunc(fs, func(f fragment) bool { return f.file == relaySet && f.yaml != "" }) {
				t.Errorf("proposals %+v, want the relay's measures proposed in its set", fs)
			}
		})
	})
}

// settlesAll is settles over every capture of the roost at dir in one run of propose, applying what all of them propose
// together.
func settlesAll(t *testing.T, dir string) {
	t.Helper()
	before := gapCount(t, dir)
	for round := range 4 {
		all, err := author.Propose(author.Request{Roost: dir})
		if err != nil {
			t.Fatalf("round %d: Propose = %v", round, err)
		}
		wrote := false
		for _, ps := range all {
			for _, f := range fragments(t, ps.Text()) {
				wrote = wrote || f.yaml != ""
			}
			applied(t, dir, ps.Text())
		}
		if code, said := check(t, dir); code != 0 {
			t.Fatalf("round %d: roost check exited %d on what one run proposed: %s", round, code, said)
		}
		if !wrote {
			settledFrom(t, dir, round, before)
			return
		}
	}
	t.Fatal("propose still writes after four rounds")
}

// A run over every capture of the roost proposes nothing twice, and what all its captures propose, applied together, the
// check takes: two captures of one set that show a measure no row binds, two captures at one new level of their
// model's tree, and two at two new levels; a level set whose relay's set another bundle selects, that bundle binding
// the relay's measures in a set of its own, alone or beside a second capture at its level, and two levels whose bundles
// share a relay's set that binds none of its sensors, either capture first; and in either order, a level
// set beside rows of a relay's set its bundle selects that its capture does not show, and a capture listed beside the
// primary beside rows of the set it does not show. Of two such captures, the one that proposes first holds.
func TestProposeRun(t *testing.T) {
	cases := []struct {
		name string
		dir  func(t *testing.T) string
	}{
		{"two captures of one set that show a measure no row binds", func(t *testing.T) string {
			n := bindable(t)
			dir := placedBeside(t, authortest.Sensors(n+6), authortest.Sensors(n+6)...)
			applied(t, dir, proposals(t, dir))
			return dir
		}},
		{"two captures at one new level", func(t *testing.T) string {
			dir := leveled(t, "L2", "SYN-SYS-1", nil)
			authortest.CaptureOff(t, dir, machines.Crafted(t, relayAt("L2", "SYN-SYS-1")...),
				"relay", "cap2")
			return dir
		}},
		{"two captures at two new levels", func(t *testing.T) string {
			dir := leveled(t, "L2", "SYN-SYS-1", nil)
			authortest.Probed(t, dir, machines.Crafted(t, relayAt("L3", "SYN-SYS-1")...), "relay", "cap3")
			return dir
		}},
		{"a level set whose relay's set another bundle selects, binding the relay's measures in a set of its own, " +
			"placed before the primary proposes", func(t *testing.T) string { return relayRowsInBMC(t, "acap") }},
		{"the same, placed after", func(t *testing.T) string { return relayRowsInBMC(t, "zcap") }},
		{"two levels whose bundles share a relay's set that binds none of its sensors, the level set's capture first",
			func(t *testing.T) string { return relayUnboundBeside(t, "acap") }},
		{"the same, the level set's capture last", func(t *testing.T) string { return relayUnboundBeside(t, "zcap") }},
		{"the same, with a second capture at the new level", func(t *testing.T) string {
			dir := relayRowsInBMC(t, "cap")
			authortest.Probed(t, dir, machines.Crafted(t, append(relayAt("L2", "SYN-SYS-1"),
				authortest.RelaySensors(7)...)...), "relay", "cap2")
			return dir
		}},
	}
	// Each of these runs over its captures in both orders: acap proposes first, zcap last.
	for _, second := range []string{"acap", "zcap"} {
		cases = append(cases, struct {
			name string
			dir  func(t *testing.T) string
		}{"a level set, and rows of a relay's set it selects that its capture does not show, " + second,
			func(t *testing.T) string {
				n, dir := bindable(t), authortest.Empty(t)
				authortest.Probed(t, dir, machines.Crafted(t, append(relayAt("L1", "SYN-SYS-1"),
					authortest.RelaySensors(n+6)...)...), "relay", "scafcap")
				if _, err := author.Scaffold(t.Context(),
					author.Request{Roost: dir, Capture: "scafcap", Platform: "scaf"}); err != nil {
					t.Fatalf("Scaffold = %v", err)
				}
				authortest.Probed(t, dir, machines.Crafted(t, append(relayAt("L2", "SYN-SYS-1"),
					authortest.RelaySensors(n)...)...), "relay", second)
				return dir
			}}, struct {
			name string
			dir  func(t *testing.T) string
		}{"a capture listed beside the primary, and rows of the set its capture does not show, " + second,
			func(t *testing.T) string {
				model := machines.Replace("machines/plain.yaml", "      Name: System\n",
					"      Name: System\n      Model: S1\n")
				n, dir := bindable(t), authortest.Empty(t)
				authortest.Probed(t, dir, machines.Crafted(t, append(authortest.Sensors(n+6), model)...), "plain",
					"first")
				if _, err := author.Scaffold(t.Context(),
					author.Request{Roost: dir, Capture: "first", Platform: "scaf"}); err != nil {
					t.Fatalf("Scaffold = %v", err)
				}
				authortest.CaptureOf(t, dir, machines.Crafted(t, append(authortest.Sensors(n), powerOf("Off"),
					model)...), "plain", second)
				return dir
			}})
	}
	t.Run("T-ROOST-106", func(t *testing.T) {
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) { settlesAll(t, c.dir(t)) })
		}
	})
	// The capture of the two that proposes first holds: acap's listing, or the rows of the primary acap would not show.
	t.Run("T-ROOST-109", func(t *testing.T) {
		for _, c := range cases[len(cases)-4:] {
			t.Run(c.name, func(t *testing.T) {
				dir := c.dir(t)
				all, err := author.Propose(author.Request{Roost: dir})
				if err != nil {
					t.Fatalf("Propose = %v", err)
				}
				listed, rows, unshown := false, 0, 0
				for _, ps := range all {
					for _, f := range fragments(t, ps.Text()) {
						switch {
						case f.class == "untagged" && ps.Capture != "first" && ps.Capture != "scafcap":
							listed = f.yaml != ""
						case f.class == "quantity" && f.at == "/stated":
							rows++
						case f.class == "quantity" && slices.Contains(f.judgements, unserved):
							unshown += f.count
						}
					}
				}
				acap := strings.HasSuffix(c.name, "acap")
				if listed != acap || !acap && rows == 0 || (unshown == 6) != acap {
					t.Errorf("listed %v, %d rows proposed and %d measures judged unshown; want the capture listed "+
						"and the 6 measures of the primary it does not show judged where it proposes first, else "+
						"their rows proposed and it not listed", listed, rows, unshown)
				}
			})
		}
	})
}

// roost check models each capture a set lists beside its primary, as it models the primary: one the rows of its bundle
// do not bind is refused, naming the bundle, the capture and the row; one the tree models is taken, a capture of the
// host off that still shows its last boot running among them. Propose lists a capture only where check would take it
// listed.
func TestCheckEntries(t *testing.T) {
	t.Parallel()
	const refused = "tyto roost check: platforms/scaf/bundles/b1.yaml with the capture cap is refused: the platform " +
		"cannot model the capture: "
	// relayBeside is a tree scaffolded from the relay machine's capture first, and cap, its host off, from from.
	relayBeside := func(from func(t *testing.T) string) func(t *testing.T) string {
		return func(t *testing.T) string {
			dir := authortest.Empty(t)
			authortest.Probed(t, dir, "", "relay", "first")
			if _, err := author.Scaffold(t.Context(),
				author.Request{Roost: dir, Capture: "first", Platform: "scaf"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			authortest.CaptureOff(t, dir, from(t), "relay", "cap")
			return dir
		}
	}
	cases := []struct {
		name  string
		dir   func(t *testing.T) string
		entry string
		want  string
	}{
		{"a capture beside the primary that shows the primary's measures", func(t *testing.T) string {
			return placedBeside(t, authortest.Sensors(5), authortest.Sensors(5)...)
		}, "    hostPower: \"off\"\n", ""},
		{"a capture beside the primary that shows none of its measures", func(t *testing.T) string {
			return placedBeside(t, authortest.Sensors(5))
		}, "    hostPower: \"off\"\n", refused + "row 1 of controllers/bmc/L1.yaml matches no captured place"},
		{"a capture of the host off that still shows its last boot running, as a BMC leaves it",
			relayBeside(func(t *testing.T) string { return machines.Own(t) }), "", ""},
	}
	t.Run("T-ROOST-107", func(t *testing.T) {
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				dir := c.dir(t)
				listedBeside(t, dir, "first", "  - sanitized: cap\n"+c.entry)
				code, said := check(t, dir)
				switch {
				case c.want == "" && code != 0:
					t.Errorf("roost check exited %d: %s, want the capture taken", code, said)
				case c.want != "" && (code != 4 || strings.TrimSpace(said) != c.want):
					t.Errorf("roost check exited %d: %s, want 4 and %q", code, said, c.want)
				}
			})
		}
	})
	// What roost check would refuse listed, propose judges and does not list; what it would take, propose lists.
	t.Run("T-ROOST-108", func(t *testing.T) {
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				dir := c.dir(t)
				var placed []fragment
				for _, f := range proposalsFor(t, dir, "cap") {
					if f.class == "untagged" {
						placed = append(placed, f)
					}
				}
				why := "roost check would refuse the capture listed, at platforms/scaf/bundles/b1.yaml: the platform " +
					"cannot model the capture: " + strings.TrimPrefix(c.want, refused) + ": list it by hand once the tree " +
					"models it"
				switch {
				case len(placed) != 1:
					t.Fatalf("%d fragments place the capture, want 1", len(placed))
				case c.want == "" && (placed[0].file != "platforms/scaf/controllers/bmc/L1.yaml" || placed[0].yaml == ""):
					t.Errorf("placed %+v, want the capture listed in the BMC's set", placed[0])
				case c.want != "" && (placed[0].yaml != "" || !slices.Contains(placed[0].judgements, why)):
					t.Errorf("placed %+v, want no value and the judgement %q", placed[0], why)
				}
			})
		}
	})
}

// listedBeside lists entry in the BMC's set of tree scaf of the roost at dir, after the capture first.
func listedBeside(t *testing.T, dir, first, entry string) {
	t.Helper()
	const set = "platforms/scaf/controllers/bmc/L1.yaml"
	data := string(readFile(t, dir, set))
	at := strings.Index(data, "  - sanitized: "+first+"\n")
	if at < 0 {
		t.Fatalf("the set lists no %s:\n%s", first, data)
	}
	end := at + len("  - sanitized: "+first+"\n")
	for strings.HasPrefix(data[end:], "    ") {
		end += strings.IndexByte(data[end:], '\n') + 1
	}
	writeFile(t, dir, set, data[:end]+entry+data[end:])
}

// A measure a row of a pattern binds is bound: gaps lists none, propose writes no row of it and no second signal, and
// roost check takes the tree.
func TestPatternBound(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-113", func(t *testing.T) {
		const (
			set    = "platforms/scaf/controllers/bmc/L1.yaml"
			sensor = "Board_Temperature_Sensor_Of_The_Synthetic_Tray_"
		)
		// The scaffold binds each of first's 5 measures in a row of its own, which one row of a pattern replaces.
		dir := placedBeside(t, authortest.Sensors(5), authortest.Sensors(5)...)
		applied(t, dir, proposals(t, dir))
		var kept []string
		lines := strings.SplitAfter(string(readFile(t, dir, set)), "\n")
		for i := 0; i < len(lines); i++ {
			if strings.Contains(lines[i], "Sensors/"+sensor) {
				i++
				continue
			}
			kept = append(kept, lines[i])
		}
		writeFile(t, dir, set, strings.Join(kept, "")+"  - at: \"/redfish/v1/Chassis/1/Sensors/"+sensor+"{n}#/Reading\"\n"+
			"    source: \"q:chassis.chassis-1-sensors-"+strings.ReplaceAll(strings.ToLower(sensor), "_", "-")+
			"{n}-reading\"\n")
		if code, said := check(t, dir); code != 0 {
			t.Fatalf("roost check exited %d on the pattern: %s", code, said)
		}
		if got := gapsOf(t, dir, "quantity"); len(got) != 0 {
			t.Errorf("gaps %v, want none of the measures the pattern binds", got)
		}
		for _, f := range fragments(t, proposals(t, dir)) {
			if f.yaml != "" && (f.at == "/stated" || strings.HasPrefix(f.at, "/signals/")) {
				t.Errorf("proposed %+v, want no row or signal of a measure the pattern binds", f)
			}
		}
	})
}
