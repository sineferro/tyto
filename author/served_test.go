// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"errors"
	"slices"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/ingest/generate"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/author/authortest"
)

// A run reads the captures a set lists within a bound: past it, a measure whose row a capture listed would have to show
// is judged and not proposed, where within it the row is proposed.
func TestServedBound(t *testing.T) {
	t.Run("T-ROOST-111", func(t *testing.T) {
		const set = "platforms/scaf/controllers/bmc/L1.yaml"
		model := machines.Replace("machines/plain.yaml", "      Name: System\n", "      Name: System\n      Model: S1\n")
		off := machines.Replace("machines/plain.yaml", "SerialNumber: PLAIN-SYS-0001\n      PowerState: \"On\"",
			"SerialNumber: PLAIN-SYS-0001\n      PowerState: \"Off\"")
		defer func(was int) { maxSignals = was }(maxSignals)
		maxSignals = 16
		measures := authortest.Sensors(maxSignals + 6)
		dir := authortest.Empty(t)
		authortest.Probed(t, dir, machines.Crafted(t, append(slices.Clip(measures), model)...), "plain", "first")
		if _, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "first", Platform: "scaf"}); err != nil {
			t.Fatalf("Scaffold = %v", err)
		}
		authortest.CaptureOf(t, dir, machines.Crafted(t, append(slices.Clip(measures), off, model)...), "plain", "cap")
		all, err := Propose(Request{Roost: dir, Capture: "cap"})
		if err != nil {
			t.Fatalf("Propose = %v", err)
		}
		var fs []authortest.Fragment
		for _, f := range all[0].Fragments {
			if f.File == set && f.At == "/captures" && f.Value != nil {
				fs = append(fs, authortest.Fragment{File: f.File, At: f.At, YAML: string(Emit(f.Value))})
			}
		}
		if len(fs) != 1 {
			t.Fatalf("proposals %+v, want cap listed", all[0].Fragments)
		}
		authortest.Apply(t, dir, fs)
		for _, c := range []struct {
			name   string
			most   int
			judged bool
		}{
			{"within the bound", maxServed, false},
			{"past it", 1, true},
		} {
			t.Run(c.name, func(t *testing.T) {
				defer func(was int) { maxServed = was }(maxServed)
				maxServed = c.most
				all, err := Propose(Request{Roost: dir, Capture: "first"})
				if err != nil {
					t.Fatalf("Propose = %v", err)
				}
				rows, judged := 0, 0
				for _, f := range all[0].Fragments {
					switch {
					case f.File == set && f.At == "/stated" && f.Value != nil:
						rows++
					case f.Class == "quantity" && slices.Equal(f.Judgements, []string{unread}):
						judged += f.Count
					}
				}
				if (rows == 0) != c.judged || (judged == 6) != c.judged {
					t.Errorf("%d rows proposed and %d measures judged, want the 6 judged: %v", rows, judged, c.judged)
				}
			})
		}
		t.Run("past it, the run reads no more", func(t *testing.T) {
			defer func(was int) { maxServed = was }(maxServed)
			maxServed = 1
			rs := &reads{verified: map[string]bool{}, others: map[string]other{}}
			o, err := open(Request{Roost: dir, Capture: "first"}, true, rs.verified)
			if err != nil {
				t.Fatal(err)
			}
			defer o.close()
			if _, err := proposalsOf(o, rs); err != nil {
				t.Fatal(err)
			}
			defer rs.roost.Close()
			if !rs.full {
				t.Error("the run reads on past the bound")
			}
		})
	})
}

// Once a run has read as much of the captures sets list as it may, it reads no more of them.
func TestServedFull(t *testing.T) {
	t.Run("T-ROOST-119", func(t *testing.T) {
		p := &proposer{reads: &reads{full: true}}
		if s, err := p.served(platform.Capture{Sanitized: "cap"}); s != nil || !errors.Is(err, ErrBounds) {
			t.Errorf("served = %v, %v, want none read and the bound", s, err)
		}
	})
}

// A row is refused where a capture a bundle of its set starts shows no such place, but where the capture shows the
// set's relay dark and holds none of the set's paths, as its start skips the set's rows then.
func TestRowFitsDark(t *testing.T) {
	t.Run("T-ROOST-121", func(t *testing.T) {
		const set = "platforms/scaf/controllers/satellite/L1.yaml"
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte("kind: ControllerSet\nstated:\n  - {at: \"/r/a#/Reading\", source: \"q:a\"}\n"),
			&doc); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			name  string
			paths map[string]bool
			want  string
		}{
			{"holding none of the set's paths", map[string]bool{"/other": true}, ""},
			{"holding a path of the set's rows", map[string]bool{"/r/a": true}, unserved},
		} {
			t.Run(c.name, func(t *testing.T) {
				p := &proposer{o: &opened{name: "first"}, docs: map[string]*yaml.Node{set: &doc},
					holed: map[string]int{"b": 100}}
				rd := p.r()
				rd.trees["platforms/scaf"] = []bundleOf{{file: "b", sets: map[string]string{"satellite": set}}}
				rd.listed[set] = []platform.Capture{{Sanitized: "dark"}}
				rd.served["\x00dark"] = &served{places: map[string]bool{}, paths: c.paths,
					answered: map[string]bool{"bmc": true}}
				if got := p.rowFits(set, "/r/b#/Reading"); got != c.want {
					t.Errorf("rowFits = %q, want %q", got, c.want)
				}
			})
		}
	})
}

// A set's rows are read as the run holds them: those proposed earlier in the run count in its paths and in the room
// its bundle has left, a literal row as one of the rows a pattern's tries and places leave room for.
func TestRowsHeld(t *testing.T) {
	t.Run("T-ROOST-112", func(t *testing.T) {
		const set = "platforms/scaf/controllers/bmc/L1.yaml"
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte("kind: ControllerSet\nstated:\n  - {at: \"/a#/Reading\", source: \"q:a\"}\n"),
			&doc); err != nil {
			t.Fatal(err)
		}
		p := &proposer{docs: map[string]*yaml.Node{set: &doc}, holed: map[string]int{"b": 3}}
		b := bundleOf{file: "b", sets: map[string]string{"bmc": set}}
		if got := p.rowRoom(b, []string{set}); got != 2 {
			t.Fatalf("room %d beside one literal row, want 2", got)
		}
		p.apply(Fragment{File: set, At: "/stated", Value: List{Map{{"at", "/b#/Reading"}, {"source", "q:b"}}}})
		if rr := p.rowsOf(set); !rr.paths["/b"] || !rr.paths["/a"] || len(rr.rows) != 2 {
			t.Errorf("rows %+v, want the row proposed beside the one the file states", rr.rows)
		}
		if got := p.rowRoom(b, []string{set}); got != 1 {
			t.Errorf("room %d beside the row proposed, want 1", got)
		}
		p.apply(Fragment{File: set, At: "/stated", Value: List{Map{{"at", "/c#/Reading"}, {"source", "q:c"}}}})
		if got := p.rowRoom(b, []string{set}); got != 0 {
			t.Errorf("room %d beside three literal rows of three, want 0", got)
		}
		if len(p.entriesOf(set)) != 0 {
			t.Fatal("the set lists captures")
		}
		p.apply(Fragment{File: set, At: "/captures", Value: List{Map{{"sanitized", "listed"}}}})
		if es := p.entriesOf(set); len(es) != 1 || es[0].Sanitized != "listed" {
			t.Errorf("captures %+v, want the one the run lists", es)
		}
	})
}

// A place another bundle that selects a set binds in a set of its own is bound in the set that lists the capture, to the
// signal that bundle's row of that place alone names; one a row of a pattern binds there is judged, and so is one where
// no set of the tree lists the capture.
func TestBesideOf(t *testing.T) {
	t.Run("T-ROOST-123", func(t *testing.T) {
		const (
			tree  = "platforms/scaf"
			sat   = tree + "/controllers/satellite/L1.yaml"
			l1    = tree + "/controllers/bmc/L1.yaml"
			l2    = tree + "/controllers/bmc/L2.yaml"
			hw    = tree + "/hardware.yaml"
			place = "/r/a#/Reading"
		)
		node := func(text string) *yaml.Node {
			var doc yaml.Node
			if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
				t.Fatal(err)
			}
			return &doc
		}
		pattern := "a row of a pattern, or of no signal, binds the place in a set of another bundle that selects the set: " +
			"bind it in this set by hand, to what that row binds it to"
		both := []bundleOf{{file: "b1", sets: map[string]string{"bmc": l1, "satellite": sat}},
			{file: "b2", sets: map[string]string{"bmc": l2, "satellite": sat}}}
		for _, c := range []struct {
			name, row, listed  string
			own, why, held, at string
			bundles            []bundleOf
			run                bool
		}{
			{"a row of the place alone", `{at: "/r/a#/Reading", source: "q:a"}`, l2, l2, "", "a", l1, nil, false},
			{"a row of a pattern", `{at: "/r/{x}#/Reading", source: "q:a"}`, l2, l2, pattern, "", l1, nil, false},
			{"a row of a signal the run proposes", `{at: "/r/a#/Reading", source: "q:b"}`, l2, l2, "", "b", l1, nil, true},
			{"a row of a bundle that does not select the set", `{at: "/r/a#/Reading", source: "q:a"}`, l2, "", "", "", "",
				[]bundleOf{{file: "b1", sets: map[string]string{"bmc": l1}},
					{file: "b2", sets: map[string]string{"bmc": l2, "satellite": sat}}}, false},
			{"a capture no set of the tree lists", `{at: "/r/a#/Reading", source: "q:a"}`, "platforms/other/x/L1.yaml",
				sat, "a set of another bundle that selects the set binds the place, and the bundle selects the set " +
					"that lists the capture too: bind it by hand", "", l1, nil, false},
			{"a row of a signal the tree does not hold", `{at: "/r/a#/Reading", source: "q:z"}`, l2, l2, pattern, "", l1,
				nil, false},
			{"a capture listed in a set of that bundle", `{at: "/r/a#/Reading", source: "q:a"}`, l1, sat,
				"a set of another bundle that selects the set binds the place, and the bundle selects the set " +
					"that lists the capture too: bind it by hand", "", l1, nil, false},
			{"a row of another place", `{at: "/r/b#/Reading", source: "q:a"}`, l2, "", "", "", "", nil, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				p := &proposer{o: &opened{name: "cap"}, listedAs: &held{file: c.listed},
					rs: []generate.Resource{{Path: "/r/a", Body: []byte(`{"Reading": 1}`), Controller: "satellite"}},
					docs: map[string]*yaml.Node{sat: node("kind: ControllerSet\n"), l2: node("kind: ControllerSet\n"),
						l1: node("kind: ControllerSet\nstated:\n  - " + c.row + "\n"), hw: node("signals:\n  a: {from: 1}\n")}}
				p.r().trees[tree] = both
				if c.bundles != nil {
					p.r().trees[tree] = c.bundles
				}
				if c.run {
					p.run().signals[hw+" b"] = true
				}
				own, why, held, at := p.besideOf(sat, hw, place)
				if own != c.own || why != c.why || held != c.held || at != c.at {
					t.Errorf("besideOf = %q, %q, %q, %q; want %q, %q, %q, %q", own, why, held, at, c.own, c.why, c.held,
						c.at)
				}
			})
		}
	})
}
