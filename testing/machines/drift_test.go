// SPDX-License-Identifier: BSD-3-Clause

package machines_test

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/testing/machines"
)

// mockup is the vendored DMTF mockup the machine public-rackmount1 is generated from.
var mockup = filepath.Join("..", "testdata", "dmtf", "public-rackmount1")

// drifts lists where the mockup at dir and the resources a machine serves disagree, both ways: a file with no resource, a
// resource with no file, and a body that is not the file's. A JSON file is held to its resource by its compact form,
// $metadata byte for byte.
func drifts(t *testing.T, dir string, served []roost.Served) []string {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.Name() != "index.json" && rel != "$metadata/index.xml" {
			return nil
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		at := "/redfish/v1"
		if d := path.Dir(rel); d != "." {
			at += "/" + d
		}
		files[at] = body
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	held := map[string]bool{}
	for _, s := range served {
		held[s.Path] = true
		file, ok := files[s.Path]
		if !ok {
			out = append(out, "no file for "+s.Path)
			continue
		}
		if s.ContentType == "" {
			var b bytes.Buffer
			if err := json.Compact(&b, file); err != nil {
				t.Fatalf("%s is not JSON: %v", s.Path, err)
			}
			file = b.Bytes()
		}
		if !bytes.Equal(file, s.Body) {
			out = append(out, "body differs at "+s.Path)
		}
	}
	for p := range files {
		if !held[p] {
			out = append(out, "no resource for "+p)
		}
	}
	slices.Sort(out)
	return out
}

func rackmount(t *testing.T) []roost.Served {
	t.Helper()
	x, err := machines.Named(t, "public-rackmount1").Machine.Expand(nil)
	if err != nil {
		t.Fatal(err)
	}
	return x.Serve()
}

// copied is a copy of the mockup in a new directory.
func copied(t *testing.T) string {
	t.Helper()
	out := t.TempDir()
	err := filepath.WalkDir(mockup, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(mockup, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(out, rel), 0o750)
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(out, rel), body, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMockupDrift(t *testing.T) {
	t.Parallel()
	served := rackmount(t)
	t.Run("the machine serves the mockup, each file and each resource", func(t *testing.T) {
		if got := drifts(t, mockup, served); len(got) != 0 {
			t.Errorf("the machine and the mockup differ: %s", strings.Join(got, "; "))
		}
		if len(served) < 200 {
			t.Errorf("%d resources, want the whole mockup", len(served))
		}
	})
	t.Run("a changed body is found", func(t *testing.T) {
		dir := copied(t)
		file := filepath.Join(dir, "Chassis", "index.json")
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, bytes.Replace(body, []byte(`"Name"`), []byte(`"Named"`), 1), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := drifts(t, dir, served); !slices.Equal(got, []string{"body differs at /redfish/v1/Chassis"}) {
			t.Errorf("drifts %v, want the changed body alone", got)
		}
	})
	t.Run("a changed $metadata is found", func(t *testing.T) {
		dir := copied(t)
		file := filepath.Join(dir, "$metadata", "index.xml")
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, append(body, ' '), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := drifts(t, dir, served); !slices.Equal(got, []string{"body differs at /redfish/v1/$metadata"}) {
			t.Errorf("drifts %v, want the changed $metadata alone", got)
		}
	})
	t.Run("an extra file is found", func(t *testing.T) {
		dir := copied(t)
		if err := os.MkdirAll(filepath.Join(dir, "Extra"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "Extra", "index.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := drifts(t, dir, served); !slices.Equal(got, []string{"no resource for /redfish/v1/Extra"}) {
			t.Errorf("drifts %v, want the extra file alone", got)
		}
	})
	t.Run("an extra resource is found", func(t *testing.T) {
		more := append(slices.Clone(served), roost.Served{Path: "/redfish/v1/Extra", Body: []byte(`{}`)})
		if got := drifts(t, mockup, more); !slices.Equal(got, []string{"no file for /redfish/v1/Extra"}) {
			t.Errorf("drifts %v, want the extra resource alone", got)
		}
	})
	t.Run("a file that is no resource of the mockup is left alone", func(t *testing.T) {
		dir := copied(t)
		if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := drifts(t, dir, served); len(got) != 0 {
			t.Errorf("drifts %v, want none for a file that is not a resource", got)
		}
	})
}

func TestRackmountGenerator(t *testing.T) {
	t.Parallel()
	t.Run("the test roost is the roost with the machine added, and the repository's roost is left alone", func(t *testing.T) {
		own, err := machines.Prepare(machines.Own(t))
		if err != nil || own != machines.Own(t) {
			t.Fatalf("Prepare of the copy = %s, %v", own, err)
		}
		repo := filepath.Join("..", "roost")
		for dir, want := range map[string]bool{own: true, repo: false} {
			_, err := os.Stat(filepath.Join(dir, "machines", machines.RackmountName+".yaml"))
			if (err == nil) != want {
				t.Errorf("%s holds the machine = %v, want %v", dir, err == nil, want)
			}
		}
		if got, err := machines.Prepare(repo); err != nil || got != own {
			t.Errorf("Prepare(repository roost) = %s, %v; want the copy %s", got, err, own)
		}
	})
	t.Run("the repository's roost named through a link is prepared as the copy", func(t *testing.T) {
		repo, err := filepath.Abs(filepath.Join("..", "roost"))
		if err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(t.TempDir(), "roost")
		if err := os.Symlink(repo, link); err != nil {
			t.Fatal(err)
		}
		if got, err := machines.Prepare(link); err != nil || got != machines.Own(t) {
			t.Errorf("Prepare(link to the repository roost) = %s, %v; want the copy", got, err)
		}
	})
	t.Run("a mockup with a body that is not JSON is refused, naming its resource", func(t *testing.T) {
		dir := copied(t)
		if err := os.WriteFile(filepath.Join(dir, "Chassis", "index.json"), []byte(`{"a": `), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := machines.Rackmount(dir)
		if err == nil || !strings.Contains(err.Error(), "/redfish/v1/Chassis") {
			t.Errorf("Rackmount = %v, want a refusal naming /redfish/v1/Chassis", err)
		}
	})
	t.Run("numbers and member order are kept as the mockup writes them", func(t *testing.T) {
		dir := t.TempDir()
		src := "{\"z\": 1.50,\n\"a\": [1e3, null, true], \"s\": \"<&>\"}"
		if err := os.WriteFile(filepath.Join(dir, "index.json"), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := machines.Rackmount(dir)
		if err != nil || !bytes.Contains(got, []byte(`    body: {"z": 1.50, "a": [1e3, null, true], "s": "<&>"}`+"\n")) {
			t.Errorf("Rackmount = %q, %v", got[len(got)-120:], err)
		}
	})
	t.Run("a roost other than the test roost is left alone", func(t *testing.T) {
		dir := t.TempDir()
		got, err := machines.Prepare(dir)
		if err != nil || got != dir {
			t.Fatalf("Prepare(%s) = %s, %v; want it as given", dir, got, err)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("Prepare wrote %d entries into another roost", len(entries))
		}
	})
}
