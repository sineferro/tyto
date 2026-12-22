// SPDX-License-Identifier: BSD-3-Clause

package machines

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/marker"
)

// gitRoost is a new git work tree holding files, each staged where track says, and ignoring the file ignored.
func gitRoost(t *testing.T, files map[string]bool, ignored string) string {
	t.Helper()
	dir := t.TempDir()
	files[".gitignore"] = true
	for rel := range files {
		body := "x\n"
		if rel == ".gitignore" {
			body = ignored + "\n"
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	for rel, track := range files {
		if track {
			git("add", "--", rel)
		}
	}
	return dir
}

// mockupOf is a mockup of the service root alone.
func mockupOf(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.json"), []byte(`{"@odata.id": "/redfish/v1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// listed is every file under dir, by its path from dir.
func listed(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func TestMadeRoost(t *testing.T) {
	t.Parallel()
	t.Run("the files git tracks or would track are copied, the ignored ones are not, and all is read-only", func(t *testing.T) {
		src := gitRoost(t, map[string]bool{"roost.yaml": true, "scenarios/new.yaml": false, "local/raw.json": false},
			"local/")
		dir, err := made(t.TempDir(), src, mockupOf(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { removeTree(dir) })
		want := []string{".gitignore", "machines/" + RackmountName + ".yaml", "roost.yaml", "scenarios/new.yaml"}
		if got := listed(t, dir); !slices.Equal(got, want) {
			t.Errorf("the copy holds %v, want %v", got, want)
		}
		err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if want := map[bool]fs.FileMode{true: 0o500, false: 0o400}[d.IsDir()]; err == nil && info.Mode().Perm() != want {
				t.Errorf("%s has mode %v, want %v", p, info.Mode().Perm(), want)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	for name, rel := range map[string]string{
		"a raw capture directory": "captures/raw/run/capture.json",
		"a marker":                "captures/sanitized/run/" + marker.Name,
	} {
		t.Run("a roost holding "+name+" is refused, and nothing is left", func(t *testing.T) {
			parent := t.TempDir()
			src := gitRoost(t, map[string]bool{"roost.yaml": true, rel: true}, "local/")
			if dir, err := made(parent, src, mockupOf(t)); err == nil || !strings.Contains(err.Error(), "raw data") {
				t.Errorf("made = %s, %v; want a refusal", dir, err)
			}
			if entries, _ := os.ReadDir(parent); len(entries) != 0 {
				t.Errorf("a refused copy left %d entries", len(entries))
			}
		})
	}
	t.Run("a directory that is not a git work tree is refused", func(t *testing.T) {
		if dir, err := made(t.TempDir(), t.TempDir(), mockupOf(t)); err == nil {
			t.Errorf("made = %s, nil; want a refusal", dir)
		}
	})
	t.Run("the copies of ended processes are removed, a live one's kept", func(t *testing.T) {
		parent := t.TempDir()
		ended := exec.Command("true")
		if err := ended.Run(); err != nil {
			t.Fatal(err)
		}
		live := filepath.Join(parent, roostPrefix+strconv.Itoa(os.Getpid())+"-a")
		gone := filepath.Join(parent, roostPrefix+strconv.Itoa(ended.Process.Pid)+"-b")
		other := filepath.Join(parent, "unrelated-"+strconv.Itoa(ended.Process.Pid))
		for _, d := range []string{live, gone, other} {
			if err := os.MkdirAll(filepath.Join(d, "machines"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := written(gone, map[string][]byte{"machines/m.yaml": []byte("x")}); err != nil {
			t.Fatal(err)
		}
		prune(parent)
		for d, want := range map[string]bool{live: true, gone: false, other: true} {
			if _, err := os.Stat(d); (err == nil) != want {
				t.Errorf("%s stands = %v, want %v", filepath.Base(d), err == nil, want)
			}
		}
	})
}

// The test roost is made read-only whatever way its directory is written, and nothing above it is.
func TestWrittenChangesNothingOutside(t *testing.T) {
	t.Parallel()
	above := filepath.Join(t.TempDir(), "above")
	if err := os.MkdirAll(filepath.Join(above, "in", "roost"), 0o750); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(above, "in", "roost")
	t.Cleanup(func() { removeTree(dir) })
	modes := func(want map[string]fs.FileMode) {
		t.Helper()
		for d, mode := range want {
			if info, err := os.Stat(d); err != nil || info.Mode().Perm() != mode {
				t.Errorf("%s: %v (%v), want %v", d, info, err, mode)
			}
		}
	}
	if err := written(above+"/in/../in//roost/", map[string][]byte{"a/b/f": []byte("x"), "g": []byte("y")}); err != nil {
		t.Fatal(err)
	}
	modes(map[string]fs.FileMode{above: 0o750, filepath.Join(above, "in"): 0o750, dir: 0o500,
		filepath.Join(dir, "a"): 0o500, filepath.Join(dir, "a", "b"): 0o500})
	out, inner := filepath.Join(above, "in"), filepath.Join(above, "in", "other")
	if err := os.Mkdir(inner, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"../f", "a/../../f", "/f"} {
		if err := written(inner, map[string][]byte{rel: []byte("x")}); err == nil {
			t.Errorf("a file named %q was written, want it refused", rel)
		}
	}
	modes(map[string]fs.FileMode{above: 0o750, out: 0o750, inner: 0o750})

	src := gitRoost(t, map[string]bool{"roost.yaml": true}, "local/")
	made, err := made(above+"/in/../in/", src, mockupOf(t))
	if err != nil || made != filepath.Clean(made) {
		t.Fatalf("made = %q, %v; want a clean path", made, err)
	}
	t.Cleanup(func() { removeTree(made) })
	modes(map[string]fs.FileMode{above: 0o750, out: 0o750, made: 0o500})
}

// The copy outlives no process that made it. The child's standard error is read to its end, so the parent looks only
// once whatever removes the copy has let go of it.
func TestOwnIsRemovedWithItsProcess(t *testing.T) {
	t.Parallel()
	const child = "TEST_MACHINES_OWN"
	if os.Getenv(child) != "" {
		if _, err := os.Stdout.WriteString(Own(t) + "\n"); err != nil {
			t.Fatal(err)
		}
		os.Exit(0) // as a binary whose tests run no cleanup after them
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), child+"=1", "TMPDIR="+t.TempDir())
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	dir := strings.TrimSpace(string(out))
	if err != nil || !strings.HasPrefix(filepath.Base(dir), roostPrefix) {
		t.Fatalf("the child: %v, %q %q", err, out, stderr.String())
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Cleanup(func() { removeTree(dir) })
		t.Errorf("the copy stands after its process ended: %v", err)
	}
}
