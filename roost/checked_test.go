// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/roost"
)

// check is what the check of the roost at dir says of it, and what it read: it opens the roost once.
func check(dir string) (*roost.Checked, error) {
	r, err := roost.Open(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return r.Checked()
}

// checked is what check reads of the roost at dir, which must open.
func checked(t *testing.T, dir string) (*roost.Checked, error) {
	t.Helper()
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	return check(dir)
}

// checks is what the check of the roost at dir says of it: nil for a roost it takes.
func checks(dir string) error {
	_, err := check(dir)
	return err
}

// variantsOf is the variants of the machine name, as bundle and switches in a line each.
func variantsOf(t *testing.T, ch *roost.Checked, name string) []string {
	t.Helper()
	var out []string
	for _, s := range ch.Starts() {
		if s.Machine == name {
			out = append(out, fmt.Sprint(s.Bundle, s.On))
		}
	}
	return out
}

func TestChecked(t *testing.T) {
	// m1 is of a tree of the bundles b1 and b2 and has the switch s1 and the need relay; m2 has no tree.
	run := func(extra string) string {
		return scHead + extra + "steps:\n  - session: {login: admin, requests: [{method: GET, path: /redfish/v1}]}\n"
	}
	for _, c := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"a machine is checked in its default switches at every bundle of its tree", nil, []string{"b1[]", "b2[]"}},
		{"a start, a step, a parameter and a machine's own start name bundles the tree's starts already hold",
			map[string]string{
				"s.yaml": run("needs: [relay]\nstart: {bundle: b2}\nmachines: {m1: {start: {bundle: b1}}}\n"),
				"t.yaml": scHead + "needs: [relay]\nwith: {b: b2, n: 2}\nsteps:\n  - bundle: {bundle: b1}\n" +
					"  - bundle: {bundle: \"{b}\"}\n  - bundle: {bundle: \"b{n}\"}\n"},
			[]string{"b1[]", "b2[]"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ch, err := checked(t, scRoost(t, c.files))
			if err != nil {
				t.Fatal(err)
			}
			got := variantsOf(t, ch, "m1")
			if !slices.Equal(got, c.want) {
				t.Errorf("m1 is checked in %v, want %v", got, c.want)
			}
			if got := variantsOf(t, ch, "m2"); len(got) != 0 {
				t.Errorf("m2, with no platform tree, is checked in %v", got)
			}
		})
	}
	for _, c := range []struct{ name, body string }{
		{"a bundle no parameter gives",
			scHead + "needs: [relay]\nsteps:\n  - bundle: {bundle: \"{root}\"}\n"},
		{"a bundle a parameter names that the tree lacks",
			scHead + "needs: [relay]\nwith: {b: b9}\nsteps:\n  - bundle: {bundle: \"{b}\"}\n"},
		{"a bundle a machine's own parameter names that the tree lacks",
			scHead + "needs: [relay]\nwith: {b: b2}\nmachines: {m1: {with: {b: b9}}}\nsteps:\n" +
				"  - bundle: {bundle: \"{b}\"}\n"},
	} {
		t.Run(c.name+" is refused", func(t *testing.T) {
			if _, err := checked(t, scRoost(t, map[string]string{"s.yaml": c.body})); !errors.Is(err, roost.ErrNoBundle) {
				t.Errorf("Checked = %v, want the bundle refused", err)
			}
		})
	}
	t.Run("a roost that does not check is refused as Check refuses it", func(t *testing.T) {
		dir := scRoost(t, map[string]string{"s.yaml": run("needs: [relay]\nstart: {bundle: b3}\n")})
		_, err := checked(t, dir)
		want := checks(dir)
		if want == nil || err == nil || err.Error() != want.Error() {
			t.Errorf("Checked = %v, Check = %v: want the same refusal", err, want)
		}
	})
}

func TestCheckedBounds(t *testing.T) {
	// m1 is checked in b1[] and b2[]: two variants in all.
	dir := scRoost(t, map[string]string{"s.yaml": scHead + "needs: [relay]\nstart: {bundle: b2}\nsteps:\n" +
		"  - session: {login: admin, requests: [{method: GET, path: /redfish/v1}]}\n"})
	for _, c := range []struct {
		name  string
		bound int
		taken bool
	}{{"the variants of all the machines, at the bound, are taken", 2, true}, {"one past the bound they are refused", 1, false}} {
		t.Run(c.name, func(t *testing.T) {
			defer roost.SetMaxVariants(c.bound)()
			_, err := checked(t, dir)
			switch {
			case c.taken && err != nil:
				t.Errorf("%d variants: %v", c.bound, err)
			case !c.taken && (!errors.Is(err, roost.ErrVariants) ||
				err.Error() != "roost: machines hold more variants than a check takes"):
				t.Errorf("2 variants over a bound of %d: %v, want them refused", c.bound, err)
			}
		})
	}
}

// least is the fewest bytes of budget with which ok holds, found by halving; ok holds with more bytes whenever it holds
// with fewer.
func least(t *testing.T, ok func() bool) int {
	t.Helper()
	with := func(n int) bool {
		defer roost.SetPlatformBytes(n)()
		return ok()
	}
	lo, hi := 0, 1<<24
	if !with(hi) {
		t.Fatal("no budget takes it")
	}
	for hi-lo > 1 {
		if mid := (lo + hi) / 2; with(mid) {
			hi = mid
		} else {
			lo = mid
		}
	}
	return hi
}

// filesUnder is the bytes of every regular file under dir.
func filesUnder(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		n += int(info.Size())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPlatformBudget(t *testing.T) {
	dir := scRoost(t, nil)
	t.Run("each platform tree is read once for the check and the platforms it hands out", func(t *testing.T) {
		one := least(t, func() bool { _, err := checked(t, dir); return err == nil })
		// A file read twice would take twice as much; the few bytes short are those a decoder stops before.
		if all := filesUnder(t, filepath.Join(dir, "platforms")); one > all || one < all-8 {
			t.Errorf("a check takes %d bytes of budget, the tree's files hold %d", one, all)
		}
		defer roost.SetPlatformBytes(one)()
		r, err := roost.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if _, err := r.Checked(); err != nil {
			t.Fatalf("a check at the budget: %v", err)
		}
		for _, b := range []string{"b1", "b2", "b1", "b2"} {
			if pl, err := r.Platform("p1", b); err != nil || pl == nil {
				t.Errorf("no platform p1 at %s after the check spent the budget: %v", b, err)
			}
		}
		// The capabilities a tree gives are read with it, once and within the budget, whatever its bundles.
		r2, err := roost.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer r2.Close()
		if _, err := r2.Capabilities("p1"); err != nil {
			t.Errorf("the capabilities at the budget: %v", err)
		}
		if _, err := r2.Checked(); err != nil {
			t.Errorf("a check after the capabilities, at the budget: %v", err)
		}
		roost.SetPlatformBytes(one - 1)
		const spent = "roost: platforms take the roost over the bytes a check reads"
		if _, err := checked(t, dir); err == nil || err.Error() != spent {
			t.Errorf("a check one byte short: %v, want the budget spent", err)
		}
		r3, err := roost.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer r3.Close()
		if _, err := r3.Capabilities("p1"); err == nil || err.Error() != spent {
			t.Errorf("the capabilities one byte short: %v, want the budget spent", err)
		}
	})
	t.Run("the trees of one roost spend one budget between them", func(t *testing.T) {
		two := scRoost(t, nil)
		copyTree := func(from, to string) {
			at := func(name string) string { return filepath.Join(two, "platforms", name) }
			if err := os.CopyFS(at(to), os.DirFS(at(from))); err != nil {
				t.Fatal(err)
			}
		}
		copyTree("p1", "p2")
		m2 := filepath.Join(two, "platforms", "p2", "controllers", "ctl", "L1.yaml")
		body, err := os.ReadFile(m2)
		if err != nil {
			t.Fatal(err)
		}
		write(t, m2, strings.Replace(string(body), "machine: m1", "machine: m3", 1))
		write(t, filepath.Join(two, "machines", "m3.yaml"), strings.Replace(root, "plain", "dmtf", 1)+"platform: p2\n")
		one := least(t, func() bool { _, err := checked(t, dir); return err == nil })
		both := least(t, func() bool { _, err := checked(t, two); return err == nil })
		if both != 2*one {
			t.Errorf("two trees take %d bytes, one takes %d", both, one)
		}
	})
	t.Run("a tree or a bundle the roost lacks is none", func(t *testing.T) {
		r, err := roost.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		for _, c := range [][2]string{{"absent", "b1"}, {"p1", "absent"}, {"", ""}} {
			if pl, err := r.Platform(c[0], c[1]); err == nil || pl != nil {
				t.Errorf("Platform(%q, %q) = %v, %v", c[0], c[1], pl, err)
			}
		}
	})
	t.Run("a platform is read once however many starts ask, and a tree over the budget is refused", func(t *testing.T) {
		one := least(t, func() bool { _, err := checked(t, dir); return err == nil })
		defer roost.SetPlatformBytes(one)()
		r, err := roost.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		for range 5 {
			if _, err := r.Platform("p1", "b1"); err != nil {
				t.Fatalf("Platform at the budget, asked again: %v", err)
			}
		}
		roost.SetPlatformBytes(one - 1)
		short, err := roost.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer short.Close()
		if _, err := short.Platform("p1", "b1"); !errors.Is(err, roost.ErrBytes) {
			t.Errorf("Platform one byte short of the tree: %v, want the budget spent", err)
		}
	})
}

// The variants a check takes of tyto's own roost: each machine at every bundle of its tree in its default switches, and
// what its scenarios start it on.
func TestCheckedTestRoost(t *testing.T) {
	ch, err := checked(t, filepath.Join("..", "testing", "roost"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range ch.Starts() {
		got = append(got, l.Machine+" "+fmt.Sprint(l.Bundle, l.On))
	}
	want := []string{"boot b1[]", "counted b1[]", "desync b1[]", "enumerated b1[]", "host b1[]", "integrity b1[]",
		"integrity b2[]",
		"kept-target b1[]", "levels b1[]", "levels b2[l2]",
		"levels b3[l2]", "media b1[]", "media b2[]",
		"pair b1[]", "pair b2[dark-far]",
		"refuse b1[]", "relay b1[]", "riser b1[]", "riser-default b1[]", "stage b1[]", "stepped b1[]", "stepped b2[]",
		"stepped b3[]", "stored b1[]",
		"surface b1[]", "update b1[]", "uplevels b1[]", "uplevels b2[l2]", "uplevels b3[l3]"}
	if !slices.Equal(got, want) {
		t.Errorf("the test roost's variants are\n%q\nwant\n%q", got, want)
	}
}

// A capture listed in a set starts on the first bundle, by name, at the levels it shows whose exposing set takes its
// templates from that set, as a check starts it: one that selects a stand-in of the set among them, and none for a
// capture listed in the stand-in, which takes them from the set.
func TestStarting(t *testing.T) {
	t.Run("T-ROOST-120", func(t *testing.T) {
		tree := t.TempDir()
		if err := os.CopyFS(tree, os.DirFS("../testing/roost/platforms/media")); err != nil {
			t.Fatal(err)
		}
		for from, to := range map[string]string{"b2": "a", "b1": "b"} {
			bundles := filepath.Join(tree, "bundles")
			if err := os.Rename(filepath.Join(bundles, from+".yaml"), filepath.Join(bundles, to+".yaml")); err != nil {
				t.Fatal(err)
			}
		}
		for _, c := range []struct {
			holder string
			levels map[string]string
			want   string
		}{
			{"bmc/L1", nil, "a"},
			{"bmc/L2", nil, ""},
			{"bmc/L1", map[string]string{"bmc": "L1"}, "b"},
			{"bmc/L1", map[string]string{"bmc": "L3"}, ""},
		} {
			got, err := roost.Starting(os.DirFS(tree), c.holder, platform.Capture{Sanitized: "cap", Levels: c.levels})
			if err != nil || got != c.want {
				t.Errorf("Starting %s at %v = %q, %v; want %q", c.holder, c.levels, got, err, c.want)
			}
		}
		if _, err := roost.Starting(os.DirFS(t.TempDir()), "bmc/L1", platform.Capture{Sanitized: "cap"}); err == nil {
			t.Error("Starting on no tree, want it refused")
		}
	})
}

// A family that limits a suite, in its defaults or for an image, and does not say whether logins are held to the limit is a
// notice and no refusal.
func TestSuiteLimitNotice(t *testing.T) {
	const head = "apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\n"
	const suites = "ipmi: {cipherSuites: {value: [{id: 3}, {id: 17, limit: operator}], from: manual}"
	const keyed = "roles: {fw: /redfish/v1/Fw, sys: /redfish/v1/S, ch: /redfish/v1/C}\n" +
		"key: {image: {role: fw, pointer: /V, pattern: '^(?P<line>g)-(?P<channel>c)-(?P<version>l)$'}, " +
		"model: {role: sys, pointer: /M}, board: {role: ch, pointer: /M}}\n"
	ch, err := check(made(t, map[string]string{
		"families/held.yaml":   head + "defaults:\n  " + suites + ", suiteLimits: {value: true, from: manual}}\n",
		"families/image.yaml":  head + keyed + "images: [{line: g, channel: c, version: l, profile: {" + suites + "}}}]\n",
		"families/plain.yaml":  head + "defaults:\n  ipmi: {cipherSuites: {value: [{id: 3}], from: manual}}\n",
		"families/told.yaml":   head + "defaults:\n  " + suites + "}\n",
		"families/waived.yaml": head + "defaults:\n  " + suites + ", suiteLimits: {value: false, from: manual}}\n",
	}))
	if err != nil {
		t.Fatalf("Check = %v, want the roost taken", err)
	}
	const says = ".yaml limits a cipher suite and leaves out suiteLimits, so no login is held to the limit"
	if got, want := ch.Notices(), []string{"families/image" + says, "families/told" + says}; !slices.Equal(got, want) {
		t.Errorf("Notices = %q, want %q", got, want)
	}
}
