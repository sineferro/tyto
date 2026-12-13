// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/sineferro/tyto/platform"
)

// counted is a tree that counts the opens of each file.
type counted struct {
	fstest.MapFS
	opens map[string]int
}

func (c counted) Open(name string) (fs.File, error) {
	c.opens[name]++
	return c.MapFS.Open(name)
}

func TestCheck(t *testing.T) {
	t.Run("every bundle loads as Load loads it, and each file is read once for all of them", func(t *testing.T) {
		fsys := counted{tree(nil), map[string]int{}}
		loaded, err := platform.LoadBundles(fsys, []string{"b1", "b2"})
		if err != nil || len(loaded) != 2 {
			t.Fatalf("Check = %d platforms, %v", len(loaded), err)
		}
		for _, name := range slices.Sorted(maps.Keys(fsys.opens)) {
			if fsys.opens[name] != 1 {
				t.Errorf("%s was opened %d times, want once", name, fsys.opens[name])
			}
		}
		if fsys.opens["bundles/b1.yaml"] != 1 || fsys.opens["bundles/b2.yaml"] != 1 || fsys.opens["hardware.yaml"] != 1 {
			t.Errorf("the reads were %v, want each bundle and the hardware", fsys.opens)
		}
	})
	t.Run("the platforms it returns are what Load gives, bundle by bundle", func(t *testing.T) {
		bundles := []string{"b2", "b1"}
		got, err := platform.LoadBundles(tree(nil), bundles)
		if err != nil {
			t.Fatal(err)
		}
		for i, b := range bundles {
			want, err := platform.Load(tree(nil), platform.Selection{Bundle: b})
			if err != nil {
				t.Fatal(err)
			}
			alone := *got[i]
			alone.Bundles = nil
			if !reflect.DeepEqual(&alone, want) {
				t.Errorf("bundle %s: Check's platform differs from Load's", b)
			}
		}
		if reflect.DeepEqual(got[0], got[1]) {
			t.Error("the two bundles' platforms are equal, so the test compares nothing")
		}
	})
	t.Run("each platform it returns holds every bundle of the tree, and Load's holds none", func(t *testing.T) {
		got, err := platform.LoadBundles(tree(nil), []string{"b1", "b2"})
		if err != nil {
			t.Fatal(err)
		}
		for i, b := range []string{"b1", "b2"} {
			if len(got[i].Bundles) != 2 || !reflect.DeepEqual(got[i].Bundles[b], got[i].Bundle) {
				t.Errorf("bundle %s: Bundles = %v, want both bundles, its own the one it loaded", b, got[i].Bundles)
			}
		}
		if one, err := platform.Load(tree(nil), platform.Selection{Bundle: "b1"}); err != nil || one.Bundles != nil {
			t.Errorf("Load's Bundles = %v (%v), want none", one.Bundles, err)
		}
	})
	t.Run("a bundle Load refuses, Check refuses in the same words", func(t *testing.T) {
		bad := tree(map[string]string{"bundles/b2.yaml": "apiVersion: tyto/v1\nkind: Bundle\ncontrollers: {bmc: X}\n"})
		_, loaded := platform.Load(bad, platform.Selection{Bundle: "b2"})
		pls, checked := platform.LoadBundles(bad, []string{"b1", "b2"})
		if pls != nil || loaded == nil || checked == nil || checked.Error() != loaded.Error() ||
			!errors.Is(checked, platform.ErrReference) {
			t.Errorf("Check = %v, Load = %v; want the one refusal", checked, loaded)
		}
	})
}
