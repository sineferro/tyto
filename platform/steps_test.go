// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"io/fs"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
)

const (
	stepsFile = "firmware-steps.yaml"
	stepsDoc  = "apiVersion: tyto/v1\nkind: FirmwareSteps\n"
)

// steps is a firmware-steps document of the base tree's two bundles with body as its content below the header.
func steps(body string) map[string]string {
	return map[string]string{stepsFile: stepsDoc + body}
}

func TestFirmwareSteps(t *testing.T) {
	t.Run("T-MODEL-405", func(t *testing.T) {
		t.Run("a tree without the file lets every bundle follow every other", func(t *testing.T) {
			p, err := platform.Load(tree(nil), b1)
			if err != nil || p.Steps != nil {
				t.Fatalf("Load = %v, %+v; want a tree with no steps", err, p)
			}
			if !p.Steps.Follows("b1", "b2") || !p.Steps.Follows("b2", "b1") {
				t.Error("with no file a bundle does not follow another")
			}
		})
		t.Run("a tree with the file holds its graph, the same for each bundle", func(t *testing.T) {
			pls, err := platform.LoadBundles(tree(steps("next: {b1: [b2], b2: []}\n")), []string{"b1", "b2"})
			if err != nil {
				t.Fatal(err)
			}
			want := map[string][]string{"b1": {"b2"}, "b2": {}}
			for _, p := range pls {
				if p.Steps == nil || !reflect.DeepEqual(p.Steps.Next, want) {
					t.Errorf("a platform's steps are %+v, want %v", p.Steps, want)
				}
			}
		})
		t.Run("a bundle follows what its list names, itself, and nothing else", func(t *testing.T) {
			s := &platform.Steps{Next: map[string][]string{"a": {"b"}, "b": {}, "c": {"a", "b"}}}
			for _, c := range []struct {
				from, to string
				want     bool
			}{
				{"a", "b", true}, {"a", "c", false}, {"b", "a", false}, {"c", "a", true}, {"c", "b", true}, {"c", "c", true},
				{"b", "b", true}, {"a", "a", true},
			} {
				if got := s.Follows(c.from, c.to); got != c.want {
					t.Errorf("%s follows %s = %v, want %v", c.from, c.to, got, c.want)
				}
			}
		})
	})
	t.Run("T-MODEL-406", func(t *testing.T) {
		for _, c := range []struct {
			name, doc string
			is        error
		}{
			{"another kind", "apiVersion: tyto/v1\nkind: Bundle\nnext: {b1: [], b2: []}\n", platform.ErrVersion},
			{"another version", "apiVersion: tyto/v2\nkind: FirmwareSteps\nnext: {b1: [], b2: []}\n", platform.ErrVersion},
			{"an unknown key", stepsDoc + "next: {b1: [], b2: []}\nqq9: x\n", platform.ErrMalformed},
			{"a refusal that is no name", stepsDoc + "refusal: qq9 x\nnext: {b1: [], b2: []}\n", platform.ErrMalformed},
			{"a refusal written twice", stepsDoc + "refusal: qq9\nrefusal: qq8\nnext: {b1: [], b2: []}\n",
				platform.ErrMalformed},
			{"a refusal too long", stepsDoc + "refusal: " + strings.Repeat("q", 600) + "\nnext: {b1: [], b2: []}\n",
				platform.ErrMalformed},
			{"a refusal written null", stepsDoc + "refusal: ~\nnext: {b1: [], b2: []}\n", platform.ErrMalformed},
			{"a refusal written empty", stepsDoc + "refusal: \"\"\nnext: {b1: [], b2: []}\n", platform.ErrMalformed},
			{"a refusal that is not a scalar", stepsDoc + "refusal: [qq9]\nnext: {b1: [], b2: []}\n", platform.ErrMalformed},
			{"a bundle written twice", stepsDoc + "next: {b1: [], b1: [], b2: []}\n",
				platform.ErrMalformed},
			{"a list that is not a list", stepsDoc + "next: {b1: qq9, b2: []}\n",
				platform.ErrMalformed},
			{"next that is not a map", stepsDoc + "next: [b1, b2]\n", platform.ErrMalformed},
			{"a name twice in a list", stepsDoc + "next: {b1: [b2, b2], b2: []}\n",
				platform.ErrMalformed},
			{"a bundle after itself", stepsDoc + "next: {b1: [b1], b2: []}\n",
				platform.ErrMalformed},
			{"a name that is no id", stepsDoc + "next: {b1: [qq9 x], b2: []}\n",
				platform.ErrMalformed},
			{"a bundle with no list", stepsDoc + "next:\n  b1:\n  b2: []\n", platform.ErrMalformed},
			{"a null in a list", stepsDoc + "next: {b1: [b2, null], b2: []}\n", platform.ErrMalformed},
			{"a key that is no id", stepsDoc + "next: {b1: [], qq9 x: []}\n", platform.ErrMalformed},
			{"no bundle at all", stepsDoc + "", platform.ErrReference},
			{"the selected bundle left out", stepsDoc + "next: {b2: []}\n",
				platform.ErrReference},
			{"two documents", stepsDoc + "next: {b1: [], b2: []}\n---\nnext: {}\n",
				platform.ErrMalformed},
		} {
			t.Run(c.name, func(t *testing.T) {
				_, err := platform.Load(tree(map[string]string{stepsFile: c.doc}), b1)
				if !errors.Is(err, c.is) || !strings.Contains(err.Error(), stepsFile) || strings.Contains(err.Error(), "qq9") {
					t.Errorf("Load = %v, want %v naming the file and quoting none of it", err, c.is)
				}
			})
		}
		t.Run("a file that is good loads", func(t *testing.T) {
			if _, err := platform.Load(tree(steps("next: {b1: [b2], b2: [b1]}\n")), b1); err != nil {
				t.Errorf("Load = %v", err)
			}
		})
		t.Run("the file is no entry outside the layout, and a directory of the name is", func(t *testing.T) {
			bad := tree(map[string]string{stepsFile + "/x.yaml": "x"})
			if _, err := platform.Load(bad, b1); !errors.Is(err, platform.ErrMalformed) {
				t.Errorf("Load = %v, want a refusal", err)
			}
		})
	})
	t.Run("T-MODEL-407", func(t *testing.T) {
		both := []string{"b1", "b2"}
		for _, c := range []struct{ name, body string }{
			{"a bundle of the tree that is no key", "next: {b1: []}\n"},
			{"a key that is no bundle of the tree", "next: {b1: [], b2: [], qq9: []}\n"},
			{"a name in a list that is no bundle of the tree", "next: {b1: [qq9], b2: []}\n"},
		} {
			t.Run(c.name, func(t *testing.T) {
				_, err := platform.LoadBundles(tree(steps(c.body)), both)
				if !errors.Is(err, platform.ErrReference) || !strings.Contains(err.Error(), stepsFile) ||
					strings.Contains(err.Error(), "qq9") {
					t.Errorf("LoadBundles = %v, want a reference refusal naming the file and quoting none of it", err)
				}
			})
		}
		t.Run("a single load does not know the other bundles, and checks the shape alone", func(t *testing.T) {
			if _, err := platform.Load(tree(steps("next: {b1: [qq9]}\n")), b1); err != nil {
				t.Errorf("Load = %v", err)
			}
		})
	})
	t.Run("T-MODEL-408", func(t *testing.T) {
		t.Run("the file is read within the file limit", func(t *testing.T) {
			defer platform.SetLimits(32<<10, 64<<20, 1024, 4096, 4<<20)()
			fit := "next: {b1: [], b2: []}\n"
			if _, err := platform.Load(tree(steps(fit)), b1); err != nil {
				t.Fatalf("Load = %v, want the file under the limit to load", err)
			}
			_, err := platform.Load(tree(steps(fit+"# "+strings.Repeat("x", 33<<10)+"\n")), b1)
			if !errors.Is(err, platform.ErrTooLarge) || !strings.Contains(err.Error(), stepsFile) {
				t.Errorf("Load = %v, want the file refused for its size", err)
			}
		})
	})
	t.Run("T-MODEL-448", func(t *testing.T) {
		const refused = "{now: {status: 409, form: redfish, messageId: Blocked}}"
		updating := func(refusals string) string {
			return bmcWith("{firmware-update: {refusals: {" + refusals + "}}}")
		}
		// b2 alone runs a BMC level whose set takes updates; b1's takes none.
		other := func(refusals string) map[string]string {
			return map[string]string{"bundles/b2.yaml": bundle("bmc: STD-1.0.2, rly: REL-2.0"),
				bmc8Set: standInWith("{firmware-update: {refusals: {" + refusals + "}}}")}
		}
		both := []string{"b1", "b2"}
		with := func(edits map[string]string, doc string) fs.FS {
			edits[stepsFile] = stepsDoc + doc
			return tree(edits)
		}
		for _, c := range []struct {
			name  string
			fsys  fs.FS
			is    error
			bound bool // judged over every bundle
		}{
			{"a set that takes updates, and no refusal", with(map[string]string{bmcSet: updating("a: " + refused)},
				"next: {b1: [], b2: []}\n"), platform.ErrMalformed, false},
			{"a refusal the set does not state", with(map[string]string{bmcSet: updating("a: " + refused)},
				"refusal: qq9\nnext: {b1: [], b2: []}\n"), platform.ErrReference, false},
			{"a refusal where no set of any bundle takes updates", with(map[string]string{},
				"refusal: qq9\nnext: {b1: [], b2: []}\n"), platform.ErrMalformed, true},
			{"a bundle whose set takes updates and states no such refusal", with(other("a: "+refused),
				"refusal: qq9\nnext: {b1: [], b2: []}\n"), platform.ErrReference, true},
			{"no refusal where only another bundle's set takes updates", with(other("qq9: "+refused),
				"next: {b1: [], b2: []}\n"), platform.ErrMalformed, true},
		} {
			t.Run(c.name, func(t *testing.T) {
				var err error
				if c.bound {
					_, err = platform.LoadBundles(c.fsys, both)
				} else {
					_, err = platform.Load(c.fsys, b1)
				}
				if !errors.Is(err, c.is) || !strings.Contains(err.Error(), stepsFile) || strings.Contains(err.Error(), "qq9") {
					t.Errorf("load = %v, want %v naming the file and quoting none of it", err, c.is)
				}
			})
		}
		for _, c := range []struct {
			name string
			fsys fs.FS
			want string
		}{
			{"a set that states the refusal", with(map[string]string{bmcSet: updating("qq9: " + refused)},
				"refusal: qq9\nnext: {b1: [], b2: []}\n"), "qq9"},
			{"a refusal named where only another bundle's set takes updates", with(other("qq9: "+refused),
				"refusal: qq9\nnext: {b1: [], b2: []}\n"), "qq9"},
			{"no refusal where no set takes updates", with(map[string]string{}, "next: {b1: [], b2: []}\n"), ""},
		} {
			t.Run(c.name+" loads", func(t *testing.T) {
				pls, err := platform.LoadBundles(c.fsys, both)
				if err != nil {
					t.Fatalf("LoadBundles = %v", err)
				}
				if _, err := platform.Load(c.fsys, b1); err != nil {
					t.Errorf("Load = %v", err)
				}
				if got := pls[0].Steps.Refusal; got != c.want {
					t.Errorf("the platform holds the refusal %q, want %q", got, c.want)
				}
			})
		}
	})
}
