// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
)

const marker = "apiVersion: tyto/v1\nkind: Roost\n"

// tree is a platform tree of one controller with its own capture at its one level, every value synthetic.
var tree = map[string]string{
	"topology.yaml": "apiVersion: tyto/v1\nkind: Topology\ncontrollers:\n" +
		"  ctl: {family: plain, exposed: [oob], levels: [L1]}\n",
	"bundles/b1.yaml": "apiVersion: tyto/v1\nkind: Bundle\ncontrollers: {ctl: L1}\n",
	"hardware.yaml":   "apiVersion: tyto/v1\nkind: Hardware\nsku: synth\nwiring: {ctl: {}}\n",
	"controllers/ctl/L1.yaml": "apiVersion: tyto/v1\nkind: ControllerSet\n" +
		"captures: [{machine: m1}]\n",
}

// made is a roost made by Init in a new directory, with files written into it, by path.
func made(t testing.TB, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "r")
	if err := roost.Init(dir); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		write(t, filepath.Join(dir, name), body)
	}
	return dir
}

func write(t testing.TB, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// platformAt is tree under platforms/name, with edits applied: a body replaces a file, "" removes it. Its capture
// reference names the machine of the tree, m1 for p1, which it also makes.
func platformAt(name string, edits map[string]string) map[string]string {
	machine := "m1"
	if name != "p1" {
		machine = "m-" + name
	}
	out := map[string]string{"machines/" + machine + ".yaml": strings.Replace(root, "plain", "dmtf", 1) +
		"platform: " + name + "\n"}
	for f, body := range tree {
		out["platforms/"+name+"/"+f] = strings.Replace(body, "machine: m1", "machine: "+machine, 1)
	}
	for f, body := range edits {
		if body == "" {
			delete(out, "platforms/"+name+"/"+f)
			continue
		}
		out["platforms/"+name+"/"+f] = body
	}
	return out
}

// listing is every path under dir, directories marked with a trailing slash.
func listing(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			rel += "/"
		}
		out = append(out, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestInit(t *testing.T) {
	t.Run("init makes the directory a roost that checks: its marker, ignore file and kinds' directories", func(t *testing.T) {
		dir := made(t, nil)
		want := []string{".gitignore", "families/", "platforms/", "roost.yaml"}
		if got := listing(t, dir); !slices.Equal(got, want) {
			t.Errorf("init wrote %v, want %v", got, want)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "roost.yaml")); string(b) != marker {
			t.Errorf("roost.yaml is %q, want %q", b, marker)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, ".gitignore")); string(b) != "/captures/raw/\n/"+roost.SanitizedDir+"/*\n" {
			t.Errorf(".gitignore is %q, want the raw and sanitized captures ignored", b)
		}
		if err := checks(dir); err != nil {
			t.Errorf("Check of a new roost = %v", err)
		}
	})
	t.Run("an empty directory is made a roost; one holding anything is left as it is", func(t *testing.T) {
		empty := t.TempDir()
		if err := roost.Init(empty); err != nil || len(listing(t, empty)) != 4 {
			t.Errorf("Init of an empty directory = %v, wrote %v", err, listing(t, empty))
		}
		held := t.TempDir()
		write(t, filepath.Join(held, ".git", "HEAD"), "x")
		if err := roost.Init(held); !errors.Is(err, roost.ErrNotEmpty) || len(listing(t, held)) != 2 {
			t.Errorf("Init of a directory holding .git = %v, left %v; want it refused, untouched", err, listing(t, held))
		}
	})
	t.Run("a directory that cannot be made, or a file, is refused", func(t *testing.T) {
		if err := roost.Init(filepath.Join(t.TempDir(), "no", "r")); !errors.Is(err, roost.ErrMake) {
			t.Errorf("Init under a missing parent = %v, want ErrMake", err)
		}
		file := filepath.Join(t.TempDir(), "f")
		write(t, file, "x")
		if err := roost.Init(file); !errors.Is(err, roost.ErrNoDir) {
			t.Errorf("Init of a file = %v, want ErrNoDir", err)
		}
	})
}

func TestOpen(t *testing.T) {
	t.Run("a roost opens with its families, and none past tyto's own when it has no families directory", func(t *testing.T) {
		dir := made(t, map[string]string{"families/plain.yaml": "apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\n",
			"families/.gitkeep": ""})
		r, err := roost.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		own, err := profile.Families()
		if err != nil {
			t.Fatal(err)
		}
		if table, err := profile.Families(r.Families()); err != nil || !table.Has("plain") ||
			len(table.Defaults) != len(own.Defaults)+1 {
			t.Errorf("the roost's families: %v, %v; want plain beside tyto's own", table.Defaults, err)
		}
		bare := t.TempDir()
		write(t, filepath.Join(bare, "roost.yaml"), marker)
		r, err = roost.Open(bare)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if table, err := profile.Families(r.Families()); err != nil || len(table.Defaults) != len(own.Defaults) {
			t.Errorf("a roost without families loads %v, %v; want tyto's own alone", table.Defaults, err)
		}
	})
	t.Run("a families entry that is no directory, or a link to one, is refused", func(t *testing.T) {
		for name, place := range map[string]func(t *testing.T, dir string){
			"a file": func(t *testing.T, dir string) { write(t, filepath.Join(dir, "families"), "x") },
			"a link": func(t *testing.T, dir string) {
				if err := os.Mkdir(filepath.Join(dir, "elsewhere"), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("elsewhere", filepath.Join(dir, "families")); err != nil {
					t.Fatal(err)
				}
			},
		} {
			dir := t.TempDir()
			write(t, filepath.Join(dir, "roost.yaml"), marker)
			place(t, dir)
			const want = "roost: families is not laid out as a roost: not a directory"
			if _, err := roost.Open(dir); fmt.Sprint(err) != want || !errors.Is(err, roost.ErrLayout) {
				t.Errorf("%s: Open = %v, want %q", name, err, want)
			}
		}
	})
	t.Run("a directory not there is no roost to open", func(t *testing.T) {
		if _, err := roost.Open(filepath.Join(t.TempDir(), "none")); !errors.Is(err, roost.ErrNoDir) {
			t.Errorf("Open = %v, want ErrNoDir", err)
		}
	})
}

// The marker is read through the bounded reader and refused, in fixed words, unless it is a Roost's alone.
func TestMarker(t *testing.T) {
	deep := "apiVersion: tyto/v1\nkind: Roost\nx: " + strings.Repeat("[", 7) + strings.Repeat("]", 7) + "\n"
	for _, c := range []struct{ name, body, said string }{
		{"a marker of 4 KiB", marker + "#" + strings.Repeat("x", 4<<10-len(marker)-2) + "\n", ""},
		{"a marker over 4 KiB", marker + "#" + strings.Repeat("x", 4<<10-len(marker)-1) + "\n", "is over the byte limit"},
		{"a marker 8 deep, read past its depth to its unknown field", deep, "has an unknown field"},
		{"a marker 9 deep", strings.Replace(deep, "[", "[[", 1) + "]", "is nested too deep"},
		{"a marker of version v1alpha1", "apiVersion: tyto/v1alpha1\nkind: Roost\n", "has an unknown version"},
		{"no marker", "", "is missing"},
		{"another kind", "apiVersion: tyto/v1\nkind: HUNTER2\n", "is of another kind"},
		{"another version", "apiVersion: HUNTER2\nkind: Roost\n", "has an unknown version"},
		{"an unknown field", marker + "HUNTER2: x\n", "has an unknown field"},
		{"an anchor", marker + "x: &HUNTER2 y\n", "has an anchor"},
		{"two documents", marker + "---\n" + marker, "holds more than one document"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if c.name != "no marker" {
				write(t, filepath.Join(dir, "roost.yaml"), c.body)
			}
			err := checks(dir)
			switch {
			case c.said == "" && err != nil:
				t.Errorf("Check = %v, want the roost taken", err)
			case c.said != "" && fmt.Sprint(err) != "roost: roost.yaml "+c.said:
				t.Errorf("Check = %v, want %q", err, "roost: roost.yaml "+c.said)
			}
		})
	}
	t.Run("a marker that is a link out of the roost is not followed", func(t *testing.T) {
		dir, out := t.TempDir(), filepath.Join(t.TempDir(), "roost.yaml")
		write(t, out, marker)
		if err := os.Symlink(out, filepath.Join(dir, "roost.yaml")); err != nil {
			t.Fatal(err)
		}
		if err := checks(dir); err == nil {
			t.Error("Check followed a marker linked out of the roost")
		}
	})
}

func TestCheck(t *testing.T) {
	t.Run("a roost of a family and a platform tree checks, whatever lies outside the layout", func(t *testing.T) {
		files := platformAt("p1", map[string]string{"bundles/b2.yaml": tree["bundles/b1.yaml"], "bundles/.gitkeep": ""})
		files["families/plain.yaml"] = "apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\n"
		files["README.md"], files[".git/HEAD"], files["captures/raw/x/HUNTER2"] = "x", "x", "x"
		files["platforms/.gitkeep"] = ""
		if err := checks(made(t, files)); err != nil {
			t.Errorf("Check = %v", err)
		}
	})
	for _, c := range []struct {
		name  string
		files map[string]string
		said  string
	}{
		{"a family refused", map[string]string{"families/plain.yaml": "apiVersion: tyto/v1\nkind: Family\n"},
			"profile: family plain.yaml names no baseline this build has"},
		{"a family of version v1alpha1", map[string]string{"families/plain.yaml": "apiVersion: tyto/v1alpha1\nkind: Family\n" +
			"baseline: dmtf\n"}, "profile: family plain.yaml has an unknown version"},
		{"a family with the baseline's name",
			map[string]string{"families/dmtf.yaml": "apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\n"},
			"profile: family dmtf.yaml has the name of another family"},
		{"a bundle refused", platformAt("p1", map[string]string{"bundles/b2.yaml": "apiVersion: tyto/v1\nkind: Bundle\n" +
			"controllers: {ctl: L9}\n"}), "roost: platforms/p1: platform: bundles/b2.yaml names something that does not exist: " +
			"a controller or level the topology does not list"},
		{"a tree with no bundle", platformAt("p1", map[string]string{"bundles/b1.yaml": ""}),
			"roost: platforms/p1/bundles is missing"},
		{"a bundle that is no YAML file", platformAt("p1", map[string]string{"bundles/HUNTER2.yml": "x"}),
			"roost: platforms/p1/bundles is not laid out as a roost: an entry outside the layout"},
		{"a tree that holds variants", platformAt("p1", map[string]string{"variants/alt.yaml": "apiVersion: tyto/v1\n" +
			"kind: Variant\npatch: {}\n"}),
			"roost: platforms/p1: platform: variants is not valid platform data: an entry outside the layout"},
		{"a platform that is a file", map[string]string{"platforms/HUNTER2": "x"},
			"roost: platforms is not laid out as a roost: an entry outside the layout"},
		{"a platform not named by an id", platformAt("HUNTER2 x", nil),
			"roost: platforms is not laid out as a roost: an entry outside the layout"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := checks(made(t, c.files)); fmt.Sprint(err) != c.said {
				t.Errorf("Check = %v, want %q", err, c.said)
			}
		})
	}
	t.Run("a link where platforms or bundles belong is refused, not followed", func(t *testing.T) {
		dir := made(t, platformAt("p1", nil))
		if err := os.Rename(filepath.Join(dir, "platforms", "p1", "bundles"), filepath.Join(dir, "elsewhere")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../../elsewhere", filepath.Join(dir, "platforms", "p1", "bundles")); err != nil {
			t.Fatal(err)
		}
		const bundles = "roost: platforms/p1/bundles is not laid out as a roost: not a directory"
		if err := checks(dir); fmt.Sprint(err) != bundles {
			t.Errorf("Check = %v, want %q", err, bundles)
		}
		other := made(t, platformAt("p1", nil))
		if err := os.Rename(filepath.Join(other, "platforms"), filepath.Join(other, "elsewhere")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("elsewhere", filepath.Join(other, "platforms")); err != nil {
			t.Fatal(err)
		}
		const trees = "roost: platforms is not laid out as a roost: not a directory"
		if err := checks(other); fmt.Sprint(err) != trees {
			t.Errorf("Check = %v, want %q", err, trees)
		}
	})
	t.Run("a FIFO where a family belongs is refused, not waited on", func(t *testing.T) {
		dir := made(t, nil)
		if err := syscall.Mkfifo(filepath.Join(dir, "families", "fam.yaml"), 0o600); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- checks(dir) }()
		select {
		case err := <-done:
			if want := "profile: family fam.yaml is not a regular file"; fmt.Sprint(err) != want {
				t.Errorf("Check = %v, want %q", err, want)
			}
		case <-time.After(failsafe):
			t.Fatal("Check waited on the FIFO")
		}
	})
	t.Run("a directory not there is no roost to check", func(t *testing.T) {
		if err := checks(filepath.Join(t.TempDir(), "none")); !errors.Is(err, roost.ErrNoDir) {
			t.Errorf("Check = %v, want ErrNoDir", err)
		}
	})
}

// failsafe bounds the wait on a check that must not block; it is never reached when the check is right.
const failsafe = 30 * time.Second

// Each count is met by a roost at it, and refused one past it.
func TestCheckBounds(t *testing.T) {
	t.Run("256 platform trees check; 257 are refused", func(t *testing.T) {
		files := map[string]string{}
		for i := range 256 {
			for f, body := range platformAt(fmt.Sprintf("p%03d", i), nil) {
				files[f] = body
			}
		}
		files["platforms/.DS_Store"] = ""
		dir := made(t, files)
		if err := checks(dir); err != nil {
			t.Errorf("256 trees and a dotfile: %v", err)
		}
		if err := os.Mkdir(filepath.Join(dir, "platforms", "p256"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := checks(dir); fmt.Sprint(err) != "roost: platforms holds more entries than allowed" {
			t.Errorf("257 trees: %v, want them refused", err)
		}
	})
	t.Run("256 bundles of a tree check; 257 are refused", func(t *testing.T) {
		edits := map[string]string{}
		for i := 2; i <= 256; i++ {
			edits[fmt.Sprintf("bundles/b%d.yaml", i)] = tree["bundles/b1.yaml"]
		}
		dir := made(t, platformAt("p1", edits))
		if err := checks(dir); err != nil {
			t.Errorf("256 bundles: %v", err)
		}
		write(t, filepath.Join(dir, "platforms", "p1", "bundles", "b257.yaml"), tree["bundles/b1.yaml"])
		if err := checks(dir); fmt.Sprint(err) != "roost: platforms/p1/bundles holds more entries than allowed" {
			t.Errorf("257 bundles: %v, want them refused", err)
		}
	})
	t.Run("the trees' files once each, in as many bytes as a check reads, check; a byte more is refused", func(t *testing.T) {
		// Two trees of two bundles each: a tree's files are read once for both of its bundles.
		files := platformAt("p1", map[string]string{"bundles/b2.yaml": tree["bundles/b1.yaml"]})
		maps.Copy(files, platformAt("p2", map[string]string{"bundles/b2.yaml": tree["bundles/b1.yaml"]}))
		read := 0
		for name, body := range files {
			if strings.HasPrefix(name, "platforms/") {
				read += len(body)
			}
		}
		dir := made(t, files)
		defer roost.SetPlatformBytes(read)()
		if err := checks(dir); err != nil {
			t.Errorf("Check reading %d bytes: %v", read, err)
		}
		defer roost.SetPlatformBytes(read - 1)()
		if err := checks(dir); fmt.Sprint(err) != "roost: platforms take the roost over the bytes a check reads" {
			t.Errorf("Check reading %d bytes past its limit: %v", read, err)
		}
	})
}

// tyto's own test roost is a valid roost.
func TestTestRoost(t *testing.T) {
	if err := checks(filepath.Join("..", "testing", "roost")); err != nil {
		t.Errorf("the test roost: %v", err)
	}
}
