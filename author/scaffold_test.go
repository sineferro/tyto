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

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/ingest/importer"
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
