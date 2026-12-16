// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/machines"
)

func TestBounds(t *testing.T) {
	t.Run("T-ROOST-006", func(t *testing.T) {
		scaffold := func(dir string) error {
			_, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: "scaf"})
			return err
		}
		t.Run("a capture past the importer's bounds is refused as the importer refuses it", func(t *testing.T) {
			dir := authortest.Roost(t, "plain", "cap")
			was := importLimits
			t.Cleanup(func() { importLimits = was })
			importLimits = importer.Limits{Records: 1}
			if err := scaffold(dir); !errors.Is(err, importer.ErrLimit) {
				t.Errorf("Scaffold = %v, want %v", err, importer.ErrLimit)
			}
			if _, err := Find(Request{Roost: dir, Capture: "cap"}); !errors.Is(err, importer.ErrLimit) {
				t.Errorf("Find = %v, want %v", err, importer.ErrLimit)
			}
			if _, err := os.Stat(filepath.Join(dir, "platforms/scaf")); err == nil {
				t.Error("a capture past the bounds left a tree")
			}
		})
		for _, c := range []struct {
			name string
			set  func()
		}{
			{"more files than allowed", func() { maxFiles = 3 }},
			{"a file of more bytes than a tree reads", func() { maxFileBytes = 40 }},
			{"more bytes in all than allowed", func() { maxTotalBytes = 200 }},
		} {
			t.Run(c.name+" is refused with nothing written", func(t *testing.T) {
				dir := authortest.Roost(t, "relay", "cap")
				was := []int{maxFiles, maxFileBytes, maxTotalBytes}
				t.Cleanup(func() { maxFiles, maxFileBytes, maxTotalBytes = was[0], was[1], was[2] })
				c.set()
				if err := scaffold(dir); !errors.Is(err, ErrBounds) {
					t.Fatalf("Scaffold = %v, want %v", err, ErrBounds)
				}
				if _, err := os.Stat(filepath.Join(dir, "platforms")); err != nil {
					t.Errorf("the roost's own directory is gone: %v", err)
				}
				if es, _ := os.ReadDir(filepath.Join(dir, "platforms")); len(es) != 0 {
					t.Errorf("a refused scaffold left %d entries", len(es))
				}
			})
		}
		t.Run("the machine file is held to its own bound, not the tree's", func(t *testing.T) {
			dir := authortest.Roost(t, "relay", "cap")
			res, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: "a", Machine: "a"})
			if err != nil {
				t.Fatal(err)
			}
			largest, total := 0, 0
			for _, f := range res.Files {
				if strings.HasPrefix(f, "machines/") {
					continue
				}
				fi, err := os.Stat(filepath.Join(dir, f))
				if err != nil {
					t.Fatal(err)
				}
				largest, total = max(largest, int(fi.Size())), total+int(fi.Size())
			}
			was := []int{maxFileBytes, maxTotalBytes}
			t.Cleanup(func() { maxFileBytes, maxTotalBytes = was[0], was[1] })
			maxFileBytes, maxTotalBytes = largest, total
			res, err = Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: "b", Machine: "b"})
			if err != nil {
				t.Fatalf("Scaffold = %v, want the machine written past the tree's bounds", err)
			}
			if fi, err := os.Stat(filepath.Join(dir, "machines/b.yaml")); err != nil || int(fi.Size()) <= largest {
				t.Fatalf("the machine file is not past the tree's bound on a file: %v", err)
			}
		})
		t.Run("a capture of more measures than signals allowed leaves the rest unbound", func(t *testing.T) {
			dir := authortest.Roost(t, "relay", "cap")
			was := maxSignals
			t.Cleanup(func() { maxSignals = was })
			maxSignals = 2
			if err := scaffold(dir); err != nil {
				t.Fatal(err)
			}
			all, err := Find(Request{Roost: dir, Capture: "cap"})
			if err != nil {
				t.Fatal(err)
			}
			var quantities int
			for _, g := range all[0].Gaps {
				if g.Class == Quantity {
					quantities++
				}
			}
			if quantities != 6 { // six gauges, two signals, and the two counters, which no signal holds
				t.Errorf("%d measures unbound, want the 6 past the bound", quantities)
			}
		})
		t.Run("a scaffold writes a tree file past a hand-written file's size, which the tree's loader reads", func(t *testing.T) {
			was := maxSignals
			t.Cleanup(func() { maxSignals = was })
			maxSignals = 2000
			dir := authortest.Empty(t)
			authortest.Probed(t, dir, machines.Crafted(t, authortest.Sensors(2000)...), "plain", "cap")
			if err := scaffold(dir); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			if fi, err := os.Stat(filepath.Join(dir, "platforms/scaf/controllers/bmc/L1.yaml")); err != nil ||
				fi.Size() <= 384<<10 {
				t.Fatalf("the set is %v, %v: no more than a hand-written file may be, so the test proves nothing", fi, err)
			}
			tree := os.DirFS(filepath.Join(dir, "platforms/scaf"))
			if _, err := platform.Load(tree, platform.Selection{Bundle: "b1"}); err != nil {
				t.Errorf("the tree scaffolded does not load: %v", err)
			}
		})
		t.Run("a measure one tree binds is unbound in another tree that names the capture", func(t *testing.T) {
			dir := authortest.Roost(t, "relay", "cap")
			if err := scaffold(dir); err != nil {
				t.Fatal(err)
			}
			was := maxSignals
			t.Cleanup(func() { maxSignals = was })
			maxSignals = 2
			if _, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: "part"}); err != nil {
				t.Fatal(err)
			}
			all, err := Find(Request{Roost: dir, Capture: "cap"})
			if err != nil {
				t.Fatal(err)
			}
			files := map[string]int{}
			for _, g := range all[0].Gaps {
				if g.Class == Quantity {
					files[g.File]++
				}
			}
			// The relay's counters no signal holds are unbound in both, in its set; the gauges past the bound in the second
			// alone.
			want := map[string]int{"platforms/part/controllers/bmc/L1.yaml": 4, "platforms/part/controllers/satellite/L1.yaml": 2,
				"platforms/scaf/controllers/satellite/L1.yaml": 2}
			if !maps.Equal(files, want) {
				t.Errorf("measures unbound by file %v, want %v", files, want)
			}
		})
		t.Run("the gaps listed are bounded in each class, the rest counted, and what closes them said", func(t *testing.T) {
			dir := authortest.Roost(t, "relay", "cap")
			was := maxGaps
			t.Cleanup(func() { maxGaps = was })
			maxGaps = 3
			all, err := Find(Request{Roost: dir, Capture: "cap"})
			if err != nil {
				t.Fatal(err)
			}
			classes := map[string]int{}
			for _, g := range all[0].Gaps {
				classes[g.Class]++
			}
			// The capture holds more measures than the bound, and no tree binds them, so it is untagged too.
			if classes[Quantity] != 3 || classes[Untagged] != 1 || all[0].More == 0 {
				t.Errorf("Find = %+v, want 3 measures, the capture untagged and the rest counted", all)
			}
			if !slices.IsSortedFunc(all[0].Gaps, compareGaps) {
				t.Error("the gaps are not in order")
			}
			ps, err := Propose(Request{Roost: dir, Capture: "cap"})
			more := fmt.Sprintf("---\n# more: cap %d gaps past the bound of their class are not proposed: do what the "+
				"fragments of that class say, then propose again\n", all[0].More)
			if err != nil || ps[0].More != all[0].More || !strings.HasSuffix(ps[0].Text(), more) {
				t.Errorf("Propose = %v, %v, want it to end %q", ps, err, more)
			}
			if !slices.ContainsFunc(ps[0].Fragments, func(f Fragment) bool { return f.Class == Untagged }) {
				t.Errorf("Propose = %+v, want the untagged capture judged past the bound on its measures", ps)
			}
		})
	})
}

// A proposal never takes a file past the bound its loader reads it within, as the file comes out of the applier: what
// would is counted in one judged fragment of the file, and a signal is proposed only with its row, so the tree applied
// names no signal it does not hold.
func TestProposedBounds(t *testing.T) {
	t.Run("T-ROOST-099", func(t *testing.T) {
		const (
			hw  = "platforms/scaf/hardware.yaml"
			set = "platforms/scaf/controllers/satellite/L1.yaml"
			fam = "families/relayed.yaml"
		)
		over := "what is counted here would take the file, its tree or the roost's trees past the bound they are read " +
			"within, so none of it is proposed: bind it by hand where there is room"
		// scaffolded is the relay roost scaffolded, its relay's set padded by pad.
		scaffolded := func(t *testing.T, pad string) string {
			t.Helper()
			dir := authortest.Roost(t, "relay", "cap")
			if _, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(dir, set))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, set), append(data, pad...), 0o600); err != nil {
				t.Fatal(err)
			}
			return dir
		}
		// size is what the file holds, or every file under it where it is a directory.
		size := func(t *testing.T, dir, file string) [2]int {
			t.Helper()
			var n [2]int
			err := filepath.WalkDir(filepath.Join(dir, file), func(at string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				data, err := os.ReadFile(at)
				n = [2]int{n[0] + len(data), n[1] + yamlread.Most(data)}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		// applied is the proposals for the roost at dir, applied in a copy of it by the applier, and the copy.
		applied := func(t *testing.T, dir string) ([]Fragment, string) {
			t.Helper()
			all, err := Propose(Request{Roost: dir, Capture: "cap"})
			if err != nil {
				t.Fatalf("Propose = %v", err)
			}
			cp := filepath.Join(t.TempDir(), "roost")
			if err := os.CopyFS(cp, os.DirFS(dir)); err != nil {
				t.Fatal(err)
			}
			var fs []authortest.Fragment
			for _, f := range all[0].Fragments {
				mode := map[bool]string{true: "replaces", false: "at"}[f.Replace]
				if f.Create {
					mode = "create"
				}
				if f.Value != nil {
					fs = append(fs, authortest.Fragment{File: f.File, At: f.At, Mode: mode,
						YAML: strings.TrimPrefix(string(Emit(f.Value)), " ")})
				}
			}
			authortest.Apply(t, cp, fs)
			return all[0].Fragments, cp
		}
		// No proposal changes the capture, so its verify, half of each run, is left to the tests of it.
		defer func(was func(sanitize.Env, map[string]string) error) { verifyReport = was }(verifyReport)
		verifyReport = func(sanitize.Env, map[string]string) error { return nil }
		valued := func(fs []Fragment, file, at string) int {
			n := 0
			for _, f := range fs {
				if strings.HasPrefix(f.File, file) && f.Value != nil && strings.HasPrefix(f.At, at) {
					n++
				}
			}
			return n
		}
		counted := func(fs []Fragment, file string) bool {
			return slices.ContainsFunc(fs, func(f Fragment) bool {
				return strings.HasPrefix(f.File, file) && f.Value == nil && slices.Equal(f.Judgements, []string{over})
			})
		}
		// Each bound from the file as it is to past what the proposals add is swept: the file applied is within it
		// every time, and the sweep holds bounds that take every proposal, some and none.
		bound := func(v *int) func(n int) func() {
			return func(n int) func() {
				was := *v
				*v = n
				return func() { *v = was }
			}
		}
		for _, c := range []struct {
			name, file, pad string
			bound           func(n int) func()
			of              int // 0 for bytes, 1 for nodes
			at              string
		}{
			{"the tree, by bytes in all", "platforms/scaf", "", bound(&allBytes), 0, "/signals/"},
			{"the tree, by nodes in all", "platforms/scaf", "", bound(&allNodes), 1, "/signals/"},
			{"the roost's trees, by bytes in all", "platforms", "", bound(&roostBytes), 0, "/signals/"},
			{"the hardware file, by bytes", hw, "", func(n int) func() {
				was := treeBytes
				treeBytes = n
				return func() { treeBytes = was }
			}, 0, "/signals/"},
			{"the hardware file, by nodes", hw, "", func(n int) func() {
				was := treeNodes
				treeNodes = n
				return func() { treeNodes = was }
			}, 1, "/signals/"},
			{"the relay's set, padded past the hardware file, by bytes", set, "#" + strings.Repeat("x", 4<<10) + "\n",
				func(n int) func() {
					was := treeBytes
					treeBytes = n
					return func() { treeBytes = was }
				}, 0, "/stated"},
			{"the family file, by bytes", fam, "", func(n int) func() {
				was := familyBytes
				familyBytes = n
				return func() { familyBytes = was }
			}, 0, "/"},
		} {
			t.Run(c.name, func(t *testing.T) {
				dir := scaffolded(t, c.pad)
				base := size(t, dir, c.file)[c.of]
				seen := map[string]bool{}
				for step := 0; step <= 32; step++ {
					bound := base + step*map[int]int{0: 24, 1: 3}[c.of]
					restore := c.bound(bound)
					fs, cp := applied(t, dir)
					restore()
					if got := size(t, cp, c.file)[c.of]; got > bound {
						t.Fatalf("at a bound of %d the file applied holds %d", bound, got)
					}
					// A signal goes with its row, so the tree applied names none it does not hold.
					if valued(fs, hw, "/signals/") != valued(fs, set, "/stated") {
						t.Fatalf("at a bound of %d: proposals %+v, want each signal with its row", bound, fs)
					}
					// Each counter is proposed or counted once, whichever file it would take past its bound.
					overs := 0
					for _, f := range fs {
						if f.Class == "quantity" && f.Value == nil && slices.Equal(f.Judgements, []string{over}) {
							overs += f.Count
						}
					}
					if c.at != "/" && valued(fs, set, "/stated")+overs != 2 {
						t.Fatalf("at a bound of %d: proposals %+v, want each of the 2 counters proposed or counted once",
							bound, fs)
					}
					n := valued(fs, c.file, c.at)
					switch {
					case n == 0:
						seen["none"] = true
					case counted(fs, c.file):
						seen["some"] = true
					default:
						seen["all"] = true
					}
					if n == 0 && !counted(fs, c.file) {
						t.Fatalf("at a bound of %d: proposals %+v, want what is not proposed counted", bound, fs)
					}
				}
				if !seen["none"] || !seen["all"] {
					t.Errorf("the sweep saw %v, want bounds that take nothing and everything", seen)
				}
			})
		}
		t.Run("the captures of one run share what a file has room for", func(t *testing.T) {
			// What one capture proposes the run proposes no second time, so two of its proposers share room for what
			// differs between them: two proposers over one run's reads.
			const file = "kind: K\n"
			var doc yaml.Node
			if err := yaml.Unmarshal([]byte(file), &doc); err != nil {
				t.Fatal(err)
			}
			rs := &reads{}
			first := &proposer{reads: rs, docs: map[string]*yaml.Node{fam: &doc}}
			second := &proposer{reads: rs, docs: map[string]*yaml.Node{fam: &doc}}
			first.usage().files[fam] = [2]int{len(file), yamlread.Most([]byte(file))}
			a := Fragment{File: fam, At: "/a", Value: Map{{"from", "1.5"}}}
			b := Fragment{File: fam, At: "/b", Value: Map{{"from", "2.5"}}}
			defer bound(&familyBytes)(len(file) + first.sized(a)[0] + first.sized(b)[0] - 1)()
			if _, ok := second.room(b); !ok {
				t.Fatal("alone, the second capture has no room for its fragment")
			}
			first.take(a)
			if _, ok := second.room(b); ok {
				t.Error("the second capture of a run has the room the first took")
			}
		})
		t.Run("a fragment is sized at no less than the applier adds, the keys on its way included", func(t *testing.T) {
			for _, c := range []struct {
				name, file, at string
				value          any
			}{
				{"a key under keys the file lacks", "kind: K\n", "/a/b/c", Map{{"from", "counter(0)"}}},
				{"a key under a key the file holds", "kind: K\na:\n  x: 1\n", "/a/c", Map{{"from", "1.5"}}},
				{"entries of a list the file holds", "kind: K\nstated:\n  - {at: x}\n", "/stated",
					List{Map{{"at", "/p#/Reading"}, {"source", "q:s"}}}},
				{"a list under keys the file lacks", "kind: K\n", "/a/stated", List{Map{{"at", "/p#/Reading"}}}},
			} {
				t.Run(c.name, func(t *testing.T) {
					dir := t.TempDir()
					if err := os.WriteFile(filepath.Join(dir, "f.yaml"), []byte(c.file), 0o600); err != nil {
						t.Fatal(err)
					}
					var doc yaml.Node
					if err := yaml.Unmarshal([]byte(c.file), &doc); err != nil {
						t.Fatal(err)
					}
					p := &proposer{docs: map[string]*yaml.Node{"f.yaml": &doc}}
					got := p.sized(Fragment{File: "f.yaml", At: c.at, Value: c.value})
					before := size(t, dir, "f.yaml")
					authortest.Apply(t, dir, []authortest.Fragment{{File: "f.yaml", At: c.at, Mode: "at",
						YAML: strings.TrimPrefix(string(Emit(c.value)), " ")}})
					after := size(t, dir, "f.yaml")
					if got[0] < after[0]-before[0] || got[1] < after[1]-before[1] {
						t.Errorf("sized %v, want at least the %d bytes and %d nodes the applier adds", got,
							after[0]-before[0], after[1]-before[1])
					}
				})
			}
		})
		t.Run("a file with room takes them all", func(t *testing.T) {
			fs, _ := applied(t, scaffolded(t, ""))
			if valued(fs, hw, "/signals/") != 2 || valued(fs, set, "/stated") != 2 ||
				slices.ContainsFunc(fs, func(f Fragment) bool { return slices.Contains(f.Judgements, over) }) {
				t.Errorf("proposals %+v, want both counters proposed, none counted", fs)
			}
		})
	})
}

// Fragments that go together land together or not at all: where the tree has room for each alone but not for all,
// none is proposed, and they are counted where they would go over. A fragment with no room is not counted as proposed, so
// another capture of the run that has room proposes it.
func TestProposedTogether(t *testing.T) {
	t.Run("T-ROOST-110", func(t *testing.T) {
		const (
			set    = "platforms/scaf/controllers/bmc/L2.yaml"
			bundle = "platforms/scaf/bundles/b2.yaml"
			topo   = "platforms/scaf/topology.yaml"
			file   = "kind: K\n"
		)
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(file), &doc); err != nil {
			t.Fatal(err)
		}
		// proposerOver is a proposer of a run whose tree has room for what is used by the room it is given past it.
		proposerOver := func(rs *reads) *proposer {
			p := &proposer{reads: rs, docs: map[string]*yaml.Node{set: nil, bundle: nil, topo: &doc}}
			p.usage().roost, p.usage().trees["platforms/scaf"] = 0, [2]int{len(file), 1}
			return p
		}
		fs := []Fragment{
			{Count: 1, File: set, Create: true, Value: Map{{"kind", "ControllerSet"}}},
			{Count: 1, File: topo, At: "/controllers/bmc/levels", Value: List{"L2"}},
			{Count: 1, File: bundle, Create: true, Value: Map{{"kind", "Bundle"}}},
		}
		sized := func(p *proposer, fs ...Fragment) int {
			n := len(file)
			for _, f := range fs {
				n += p.sized(f)[0]
			}
			return n
		}
		valued := func(p *proposer) (n int) {
			for _, f := range p.out {
				if f.Value != nil {
					n++
				}
			}
			return n
		}
		t.Run("each alone has room, all of them do not", func(t *testing.T) {
			p := proposerOver(&reads{})
			defer func(was int) { allBytes = was }(allBytes)
			allBytes = sized(p, fs...) - 1
			for _, f := range fs {
				if _, ok := p.room(f); !ok {
					t.Fatalf("%s alone has no room", f.File)
				}
			}
			p.putAll(fs...)
			if n := valued(p); n != 0 || len(p.out) != 1 || p.out[0].File == "" || len(p.out[0].Judgements) != 1 ||
				p.out[0].Count != 1 {
				t.Errorf("proposed %+v, want none of the %d proposed, the gap they close counted once where they would "+
					"go over", p.out, len(fs))
			}
		})
		t.Run("all of them have room", func(t *testing.T) {
			p := proposerOver(&reads{})
			defer func(was int) { allBytes = was }(allBytes)
			allBytes = sized(p, fs...)
			p.putAll(fs...)
			if n := valued(p); n != len(fs) {
				t.Errorf("proposed %+v, want all %d proposed", p.out, len(fs))
			}
		})
		t.Run("one the file states already keeps the others from being proposed", func(t *testing.T) {
			p := proposerOver(&reads{})
			p.putAll(append([]Fragment{{Count: 1, File: topo, At: "/kind", Value: "Topology"}}, fs...)...)
			judged := 0
			for _, f := range p.out {
				if slices.ContainsFunc(f.Judgements, func(j string) bool { return strings.HasPrefix(j, "what goes with it") }) {
					judged++
				}
			}
			if valued(p) != 0 || judged != len(fs) {
				t.Errorf("proposed %+v, want none of the %d that go with it proposed, each judged", p.out, len(fs))
			}
		})
		t.Run("another capture's value at the same place is judged, the same value dropped", func(t *testing.T) {
			rs := &reads{}
			first, second, third := proposerOver(rs), proposerOver(rs), proposerOver(rs)
			defer func(was int) { allBytes = was }(allBytes)
			allBytes = 1 << 20
			first.put(Fragment{Count: 1, File: topo, At: "/x", Value: "1"})
			second.put(Fragment{Count: 1, File: topo, At: "/x", Value: "2"})
			third.put(Fragment{Count: 1, File: topo, At: "/x", Value: "1"})
			judged := func(p *proposer, prefix string) bool {
				return len(p.out) == 1 && p.out[0].Value == nil && slices.ContainsFunc(p.out[0].Judgements,
					func(j string) bool { return strings.HasPrefix(j, prefix) })
			}
			if valued(first) != 1 || !judged(second, "another capture of the run proposes another value") ||
				!judged(third, "another capture of the run proposes it") {
				t.Errorf("proposed %+v, %+v, %+v; want the first, the second judged another, the third the same",
					first.out, second.out, third.out)
			}
		})
		t.Run("what had no room another capture with room proposes", func(t *testing.T) {
			rs := &reads{}
			first, second := proposerOver(rs), proposerOver(rs)
			defer func(was int) { allBytes = was }(allBytes)
			allBytes = sized(first, fs[1]) - 1
			first.put(fs[1])
			allBytes = sized(first, fs[1])
			second.put(fs[1])
			if valued(first) != 0 || valued(second) != 1 {
				t.Errorf("first proposed %+v, second %+v; want only the second's proposed", first.out, second.out)
			}
		})
	})
}

// Signals proposed into a hardware file keep its signals within the entries a mapping of a tree may hold, and the key
// work of the tree within what its loader reads: past either, none of them is proposed. The key work is tallied as the
// loader tallies it, over a tree's wide mappings at any depth.
func TestProposedSignals(t *testing.T) {
	t.Run("T-ROOST-115", func(t *testing.T) {
		const hw = "platforms/scaf/hardware.yaml"
		file := "kind: Hardware\nsignals:\n"
		for i := range 300 {
			file += fmt.Sprintf("  s%d: {from: \"1\"}\n", i)
		}
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(file), &doc); err != nil {
			t.Fatal(err)
		}
		signal := func(name string) Fragment {
			return Fragment{File: hw, At: "/signals/" + name, Value: Map{{"from", "1"}}}
		}
		for _, c := range []struct {
			name          string
			bound         *int
			most, signals int
			taken         bool
		}{
			{"one more entry within the width", &width, 301, 1, true},
			{"two more past the width", &width, 301, 2, false},
			{"one more within the key work", &keyWork, 301 * 301, 1, true},
			{"two more past the key work", &keyWork, 301 * 301, 2, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				p := &proposer{reads: &reads{}, docs: map[string]*yaml.Node{hw: &doc}}
				p.usage().roost, p.usage().trees["platforms/scaf"] = 0, [2]int{len(file), yamlread.Most([]byte(file))}
				p.usage().work["platforms/scaf"] = yamlread.Work(300)
				defer func(was int) { *c.bound = was }(*c.bound)
				*c.bound = c.most
				var fs []Fragment
				for i := range c.signals {
					fs = append(fs, signal(fmt.Sprintf("new%d", i)))
				}
				if got := p.putAll(fs...); got != c.taken {
					t.Errorf("proposed %v: %+v, want %v", got, p.out, c.taken)
				}
			})
		}
		t.Run("the key work of wide mappings at any depth", func(t *testing.T) {
			nested := "a:\n  b:\n"
			for i := range 300 {
				nested += fmt.Sprintf("    s%d: 1\n", i)
			}
			nested += "small: {x: 1, y: 2}\n"
			var doc yaml.Node
			if err := yaml.Unmarshal([]byte(nested), &doc); err != nil {
				t.Fatal(err)
			}
			if _, err := yamlread.New(yamlread.Limits{Bytes: 1 << 20, Files: 1, Total: 1 << 20, Nodes: 1 << 20,
				Width: 1 << 10, Depth: 8, KeyWork: work(&doc) - 1}).Parse([]byte(nested)); err == nil {
				t.Errorf("a reader allows a key work of %d, under what the file takes", work(&doc)-1)
			}
			if work(&doc) != 300*300 {
				t.Errorf("key work %d, want that of the one wide mapping, %d", work(&doc), 300*300)
			}
		})
	})
}
