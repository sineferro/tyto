// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/roost"
)

const setAt = "controllers/ctl/L1.yaml"

// referring is a roost of the trees p1 and p2, p1 of two bundles whose set's capture is ref, with its machine
// m1 holding the switches s1 and s2 and the machines others, given by name and body.
func referring(t *testing.T, ref string, others map[string]string) string {
	t.Helper()
	files := platformAt("p1", map[string]string{"bundles/b2.yaml": tree["bundles/b1.yaml"],
		setAt: strings.Replace(tree[setAt], "captures: [{machine: m1}]", "captures: ["+ref+"]", 1)})
	for name, body := range platformAt("p2", nil) {
		files[name] = body
	}
	files["machines/m1.yaml"] = strings.Replace(root, "plain", "dmtf", 1) + "platform: p1\nswitches: [s1, s2]\n"
	for name, body := range others {
		files["machines/"+name+".yaml"] = body
	}
	return made(t, files)
}

func TestReferences(t *testing.T) {
	t.Run("each bundle of a tree starts the machine its set's reference names, with its switches", func(t *testing.T) {
		ch, err := checked(t, referring(t, "{machine: m1, on: [s2, s1]}", nil))
		if err != nil {
			t.Fatal(err)
		}
		got := variantsOf(t, ch, "m1")
		if want := []string{"b1[s2 s1]", "b2[s2 s1]"}; !slices.Equal(got, want) {
			t.Errorf("m1 starts %v, want %v", got, want)
		}
	})
	const starts = scHead + "start: {bundle: b2}\nsteps:\n" +
		"  - session: {login: admin, requests: [{method: GET, path: /redfish/v1}]}\n" +
		"  - bundle: {bundle: b1}\n"
	const onB1 = scHead + "start: {bundle: b1}\nsteps:\n" +
		"  - session: {login: admin, requests: [{method: GET, path: /redfish/v1}]}\n"
	t.Run("a scenario starts a machine on the bundle's own switches, and so adds no start", func(t *testing.T) {
		dir := referring(t, "{machine: m1, on: [s2, s1]}", nil)
		write(t, filepath.Join(dir, "scenarios", "s.yaml"), onB1)
		ch, err := checked(t, dir)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := variantsOf(t, ch, "m1"), []string{"b1[s2 s1]", "b2[s2 s1]"}; !slices.Equal(got, want) {
			t.Errorf("m1 starts %v, want %v", got, want)
		}
	})
	t.Run("a scenario starts a machine its bundle's set does not name on no switch", func(t *testing.T) {
		files := twoMachines()
		files["scenarios/s.yaml"] = starts
		ch, err := checked(t, made(t, files))
		if err != nil {
			t.Fatal(err)
		}
		if got, want := variantsOf(t, ch, "m1"), []string{"b1[s2]", "b2[]"}; !slices.Equal(got, want) {
			t.Errorf("m1 starts %v, want %v", got, want)
		}
		if got, want := variantsOf(t, ch, "m3"), []string{"b2[s1]", "b1[]"}; !slices.Equal(got, want) {
			t.Errorf("m3 starts %v, want %v", got, want)
		}
	})
	dmtf := strings.Replace(root, "plain", "dmtf", 1)
	t.Run("each bundle of a tree whose set names a sanitized capture starts that capture, and no machine", func(t *testing.T) {
		ch, err := checked(t, referring(t, "{sanitized: cap, defects: [{path: /redfish/v1/X, breaks: duplicate-name}]}",
			map[string]string{"m1": dmtf}))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range ch.Starts() {
			if s.Tree == "p1" {
				got = append(got, s.Tree+"/"+s.Bundle+" "+s.Sanitized+" ["+s.Machine+"]")
			}
		}
		if want := []string{"p1/b1 cap []", "p1/b2 cap []"}; !slices.Equal(got, want) {
			t.Errorf("starts %v, want %v", got, want)
		}
	})
	t.Run("a machine of a tree whose set names a sanitized capture is named by no set", func(t *testing.T) {
		if _, err := checked(t, referring(t, "{sanitized: cap}", nil)); !errors.Is(err, roost.ErrUnreferenced) {
			t.Errorf("Checked = %v, want %v", err, roost.ErrUnreferenced)
		}
	})
	for _, c := range []struct {
		name, ref string
		others    map[string]string
		want      error
	}{
		{"a machine the roost lacks", "{machine: gone}", nil, roost.ErrReference},
		{"a machine of no tree", "{machine: m2}", map[string]string{"m2": dmtf}, roost.ErrReference},
		{"a machine of another tree", "{machine: m-p2}", nil, roost.ErrReference},
		{"a switch the machine lacks", "{machine: m1, on: [s9]}", nil, roost.ErrReference},
		{"a machine of the tree that no set names", "{machine: m1}", map[string]string{"m2": dmtf + "platform: p1\n"},
			roost.ErrUnreferenced},
	} {
		t.Run(c.name+" is refused", func(t *testing.T) {
			if _, err := checked(t, referring(t, c.ref, c.others)); !errors.Is(err, c.want) {
				t.Errorf("Checked = %v, want %v", err, c.want)
			}
		})
	}
}

// twoMachines is a roost of a tree whose bundle b1 exposes a set that captures m1 on the switch s2, and whose bundle b2
// exposes one that captures m3 on s1.
func twoMachines() map[string]string {
	ref := strings.Replace(tree[setAt], "captures: [{machine: m1}]", "captures: [{machine: m1, on: [s2]}]", 1)
	files := platformAt("p1", map[string]string{
		"bundles/b2.yaml":         strings.Replace(tree["bundles/b1.yaml"], "ctl: L1", "ctl: L2", 1),
		"topology.yaml":           strings.Replace(tree["topology.yaml"], "levels: [L1]", "levels: [L1, L2]", 1),
		setAt:                     ref,
		"controllers/ctl/L2.yaml": "apiVersion: tyto/v1\nkind: ControllerSet\ncaptures: [{machine: m3, on: [s1]}]\n",
	})
	files["machines/m1.yaml"] = strings.Replace(root, "plain", "dmtf", 1) + "platform: p1\nswitches: [s1, s2]\n"
	files["machines/m3.yaml"] = strings.Replace(root, "plain", "dmtf", 1) + "platform: p1\nswitches: [s1]\n"
	return files
}

func TestCaptureOn(t *testing.T) {
	r, err := roost.Open(made(t, twoMachines()))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, c := range []struct {
		bundle, machine string
		want            []string
	}{
		{"b1", "m1", []string{"s2"}},
		{"b2", "m3", []string{"s1"}},
		{"b2", "m1", nil},
		{"b1", "m3", nil},
	} {
		t.Run(c.bundle+" "+c.machine, func(t *testing.T) {
			got, err := r.CaptureOn("p1", c.bundle, c.machine)
			if err != nil || !slices.Equal(got, c.want) {
				t.Errorf("CaptureOn = %v, %v, want %v", got, err, c.want)
			}
		})
	}
	if _, err := r.CaptureOn("p1", "b9", "m1"); !errors.Is(err, roost.ErrNoSuchBundle) {
		t.Errorf("a bundle the tree lacks: %v", err)
	}
}

func TestCaptureSets(t *testing.T) {
	sets := func(t *testing.T, files map[string]string) ([]string, error) {
		t.Helper()
		r, err := roost.Open(made(t, files))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		return r.CaptureSets()
	}
	files := platformAt("p1", map[string]string{
		"controllers/ctl/L2.yaml": "apiVersion: tyto/v1\nkind: ControllerSet\ncaptures: [{machine: m1}]\n",
		"controllers/ctl/L3.yaml": "apiVersion: tyto/v1\nkind: ControllerSet\ntemplatesFrom: ctl/L1\n"})
	maps.Copy(files, platformAt("p0", nil))
	got, err := sets(t, files)
	if want := []string{"p0/ctl/L1", "p1/ctl/L1", "p1/ctl/L2"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("CaptureSets = %q, %v; want %q: each tree's sets that list captures, one no bundle selects too", got, err, want)
	}
	files["platforms/p1/controllers/ctl/L3.yaml"] = "apiVersion: tyto/v1\nkind: ControllerSet\nnone: 1\n"
	if got, err := sets(t, files); !errors.Is(err, platform.ErrMalformed) {
		t.Errorf("a set file that does not read: CaptureSets = %q, %v; want ErrMalformed", got, err)
	}
}

func TestOwns(t *testing.T) {
	own := func(t *testing.T, files map[string]string) []string {
		t.Helper()
		r, err := roost.Open(made(t, files))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		got, err := r.Owns("p1", "ctl")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	two := func(second string) map[string]string {
		files := platformAt("p1", map[string]string{
			"bundles/b2.yaml": strings.Replace(tree["bundles/b1.yaml"], "ctl: L1", "ctl: L2", 1),
			"topology.yaml":   strings.Replace(tree["topology.yaml"], "levels: [L1]", "levels: [L1, L2]", 1),
			"controllers/ctl/L2.yaml": "apiVersion: tyto/v1\nkind: ControllerSet\n" +
				second,
		})
		return files
	}
	t.Run("the sets that hold a capture of their own, once each, in order", func(t *testing.T) {
		got, want := own(t, two("captures: [{machine: m1}]\n")), []string{"ctl/L1", "ctl/L2"}
		if !slices.Equal(got, want) {
			t.Errorf("Owns = %v, want %v", got, want)
		}
	})
	t.Run("a stand-in holds none of its own", func(t *testing.T) {
		if got, want := own(t, two("templatesFrom: ctl/L1\n")), []string{"ctl/L1"}; !slices.Equal(got, want) {
			t.Errorf("Owns = %v, want %v", got, want)
		}
	})
	t.Run("a tree the roost lacks is refused", func(t *testing.T) {
		r, err := roost.Open(made(t, platformAt("p1", nil)))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if got, err := r.Owns("gone", "ctl"); err == nil {
			t.Errorf("Owns = %v", got)
		}
	})
}

// A set of the exposing controller carries a key exactly where its family reads one from the image's name.
func TestSetKeys(t *testing.T) {
	const fam = "apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\n"
	const keyed = fam + "roles: {fw: /redfish/v1/Fw, sys: /redfish/v1/S, ch: /redfish/v1/C}\n" +
		"key: {image: {role: fw, pointer: /V, pattern: '^(?P<version>L[0-9])$'}, model: {role: sys, pointer: /M}, " +
		"board: {role: ch, pointer: /M}}\n"
	keyedTree := strings.Replace(tree["topology.yaml"], "family: plain", "family: keyed", 1)
	withKey := strings.Replace(tree[setAt], "captures:", "key: {image: {version: L1}}\ncaptures:", 1)
	// standIn is the tree at two levels: L1 holds the capture, and L2 stands in for it at a second bundle.
	standIn := func(l1Key, l2Key bool) map[string]string {
		l1, l2 := tree[setAt], "apiVersion: tyto/v1\nkind: ControllerSet\ntemplatesFrom: ctl/L1\n"
		if l1Key {
			l1 = withKey
		}
		if l2Key {
			l2 = strings.Replace(l2, "templatesFrom:", "key: {image: {version: L2}}\ntemplatesFrom:", 1)
		}
		return map[string]string{"topology.yaml": strings.Replace(keyedTree, "levels: [L1]", "levels: [L1, L2]", 1),
			"bundles/b2.yaml": strings.Replace(tree["bundles/b1.yaml"], "ctl: L1", "ctl: L2", 1),
			setAt:             l1, "controllers/ctl/L2.yaml": l2}
	}
	for _, c := range []struct {
		name    string
		edits   map[string]string
		refused string
	}{
		{"a stand-in and the set it stands in for, each with a key, are held", standIn(true, true), ""},
		{"a stand-in with no key is refused", standIn(true, false), "controllers/ctl/L2.yaml"},
		{"a stand-in for a set with no key, which no bundle selects, is refused", func() map[string]string {
			e := standIn(false, true)
			e["bundles/b1.yaml"] = ""
			return e
		}(), setAt},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := platformAt("p1", c.edits)
			files["families/plain.yaml"], files["families/keyed.yaml"] = fam, keyed
			_, err := checked(t, made(t, files))
			if c.refused == "" && err != nil || c.refused != "" && (!errors.Is(err, roost.ErrSetKey) ||
				!strings.Contains(err.Error(), "platforms/p1/"+c.refused)) {
				t.Errorf("Checked = %v, want a refusal of %q", err, c.refused)
			}
		})
	}
	for _, c := range []struct {
		name    string
		edits   map[string]string
		refused bool
	}{
		{"a key where the family reads one is held", map[string]string{"topology.yaml": keyedTree, setAt: withKey}, false},
		{"no key where the family reads none is held", nil, false},
		{"a key where the family reads none is refused", map[string]string{setAt: withKey}, true},
		{"no key where the family reads one is refused", map[string]string{"topology.yaml": keyedTree}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := platformAt("p1", c.edits)
			files["families/plain.yaml"], files["families/keyed.yaml"] = fam, keyed
			_, err := checked(t, made(t, files))
			if got := errors.Is(err, roost.ErrSetKey); got != c.refused || !c.refused && err != nil {
				t.Fatalf("Checked = %v, want refused for its key %v", err, c.refused)
			}
			if c.refused && !strings.Contains(err.Error(), "platforms/p1/"+setAt) {
				t.Errorf("the refusal %q names another place than the set", err)
			}
		})
	}
}
