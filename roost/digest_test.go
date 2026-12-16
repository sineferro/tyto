// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/roost"
)

// tracked is a roost holding a file of every kind the digest covers, and beside them what it leaves out.
var tracked = map[string]string{
	"families/f.yaml":                     "family",
	"sanitizer/s.yaml":                    "rules",
	"platforms/p/topology.yaml":           "topology",
	"platforms/p/controllers/bmc/L1.yaml": "set",
	"machines/m.yaml":                     "machine",
	"scenarios/s.yaml":                    "scenario",
	"tools/t.yaml":                        "tool",
	"tools/t/src/main.go":                 "source",
	"tools/t/.env":                        "a tool's dotfile",
	"goldens/g":                           "golden",
	"captures/sanitized/c/capture.json":   "sanitized",
	"captures/raw/c/capture.json":         "raw",
	"waivers/w.yaml":                      "waivers",
	"notes.txt":                           "notes",
	"machines/.draft.yaml":                "a draft",
}

// digestOf is the digest of the roost at dir.
func digestOf(t *testing.T, dir string) string {
	t.Helper()
	r, err := roost.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	d, err := r.Digest()
	if err != nil {
		t.Fatalf("Digest: %v", err)
	}
	return d
}

func TestDigest(t *testing.T) {
	t.Run("T-ROOST-066", func(t *testing.T) {
		base := digestOf(t, made(t, tracked))
		if !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(base) {
			t.Fatalf("digest %q, want sha256: and 64 hex digits", base)
		}
		if again := digestOf(t, made(t, tracked)); again != base {
			t.Errorf("the same content elsewhere digests %s, then %s", base, again)
		}
		t.Run("the form is fixed: a roost's digest is the same under every tyto", func(t *testing.T) {
			dir := made(t, map[string]string{"families/f.yaml": "x", "families/g.yaml": "y"})
			if err := os.MkdirAll(filepath.Join(dir, "tools", "t"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("x", filepath.Join(dir, "tools", "t", "l")); err != nil {
				t.Fatal(err)
			}
			const want = "sha256:f6bc750bf0b09a0c5752049e26751acb8821724646e25b23679d5712be6ba7c3"
			if got := digestOf(t, dir); got != want {
				t.Errorf("digest %s, want %s", got, want)
			}
		})
		mv := func(from, to string) func(string) error {
			return func(dir string) error { return os.Rename(filepath.Join(dir, from), filepath.Join(dir, to)) }
		}
		put := func(name, body string) func(string) error {
			return func(dir string) error {
				p := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					return err
				}
				return os.WriteFile(p, []byte(body), 0o644)
			}
		}
		chmod := func(name string, mode os.FileMode) func(string) error {
			return func(dir string) error { return os.Chmod(filepath.Join(dir, name), mode) }
		}
		link := func(target, name string) func(string) error {
			return func(dir string) error { return os.Symlink(target, filepath.Join(dir, name)) }
		}
		for _, c := range []struct {
			name   string
			change func(dir string) error
			moves  bool
		}{
			{"the marker edited", put("roost.yaml", "apiVersion: tyto/v1\nkind: Roost\n# edited\n"), true},
			{"a family edited", put("families/f.yaml", "familx"), true},
			{"a rule file edited", put("sanitizer/s.yaml", "rulex"), true},
			{"a tree's file edited", put("platforms/p/controllers/bmc/L1.yaml", "sex"), true},
			{"a machine edited", put("machines/m.yaml", "machinf"), true},
			{"a scenario edited", put("scenarios/s.yaml", "scenari"), true},
			{"a tool edited", put("tools/t.yaml", "tool "), true},
			{"a tool's source edited", put("tools/t/src/main.go", "sourcf"), true},
			{"a tool's dotfile edited", put("tools/t/.env", "edited"), true},
			{"a golden edited", put("goldens/g", "goldem"), true},
			{"a file added", put("scenarios/t.yaml", ""), true},
			{"a file removed", func(dir string) error { return os.Remove(filepath.Join(dir, "goldens/g")) }, true},
			{"a file renamed", mv("machines/m.yaml", "machines/n.yaml"), true},
			{"a file moved to another kind", mv("goldens/g", "machines/g"), true},
			{"two files' bodies swapped", func(dir string) error {
				if err := put("families/f.yaml", "rules")(dir); err != nil {
					return err
				}
				return put("sanitizer/s.yaml", "family")(dir)
			}, true},
			{"a byte moved from a name into its file", func(dir string) error {
				if err := os.Remove(filepath.Join(dir, "goldens/g")); err != nil {
					return err
				}
				return put("goldens/go", "lden")(dir)
			}, true},
			{"a link added", link("../machines/m.yaml", "tools/t/m"), true},
			{"a capture added", put("captures/sanitized/d/capture.json", "x"), false},
			{"a sanitized capture edited", put("captures/sanitized/c/capture.json", "edited"), false},
			{"a raw capture edited", put("captures/raw/c/capture.json", "edited"), false},
			{"a waiver edited", put("waivers/w.yaml", "edited"), false},
			{"the ignore file edited", put(".gitignore", "/captures/\n"), false},
			{"a git directory added", put(".git/HEAD", "ref: refs/heads/main\n"), false},
			{"a file beside the layout edited", put("notes.txt", "edited"), false},
			{"a dotfile of a kind edited", put("machines/.draft.yaml", "edited"), false},
			{"an empty directory added", func(dir string) error {
				return os.Mkdir(filepath.Join(dir, "machines", "empty"), 0o755)
			}, false},
			{"a tool source made one its owner may run", chmod("tools/t/src/main.go", 0o744), true},
			{"a tool source's other mode bits changed", chmod("tools/t/src/main.go", 0o677), false},
			{"a file's mode changed, outside a tool's source", chmod("platforms/p/controllers/bmc/L1.yaml", 0o755), false},
			{"a tool's own file made one its owner may run", chmod("tools/t.yaml", 0o755), false},
			{"a second name for a tool source added, as a hard link", func(dir string) error {
				return os.Link(filepath.Join(dir, "tools/t/src/main.go"), filepath.Join(dir, "tools/t/src/again.go"))
			}, true},
			{"a tool source named in bytes that are no UTF-8 added", put("tools/t/src/caf\xe9.c", "x"), true},
		} {
			t.Run(c.name, func(t *testing.T) {
				dir := made(t, tracked)
				if err := c.change(dir); err != nil {
					t.Fatal(err)
				}
				if got := digestOf(t, dir); (got != base) != c.moves {
					t.Errorf("digest %s, base %s; want it to move: %v", got, base, c.moves)
				}
			})
		}
		t.Run("a link counts by its target's name, and is never followed", func(t *testing.T) {
			dir := made(t, tracked)
			if err := link("../../captures/sanitized/c/capture.json", "tools/t/c")(dir); err != nil {
				t.Fatal(err)
			}
			linked := digestOf(t, dir)
			if err := put("captures/sanitized/c/capture.json", "edited")(dir); err != nil {
				t.Fatal(err)
			}
			if got := digestOf(t, dir); got != linked {
				t.Errorf("the capture a link names edited: digest %s, was %s", got, linked)
			}
		})
	})
	t.Run("T-ROOST-067", func(t *testing.T) {
		// tracked's content is 11 files, the marker's among them, and 12 directories, 69 bytes beside the marker's,
		// and its deepest name is 5 elements long: platforms/p/controllers/bmc/L1.yaml.
		const entries, depth, bytes = 23, 5, int64(len("apiVersion: tyto/v1\nkind: Roost\n")) + 69
		for _, c := range []struct {
			name           string
			entries, depth int
			bytes          int64
			ok             bool
		}{
			{"at every bound", entries, depth, bytes, true},
			{"an entry past the bound", entries - 1, depth, bytes, false},
			{"a byte past the bound", entries, depth, bytes - 1, false},
			{"a level past the bound", entries, depth - 1, bytes, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				defer roost.SetDigestLimits(c.entries, c.depth, c.bytes)()
				dir := made(t, tracked)
				r, err := roost.Open(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				d, err := r.Digest()
				switch {
				case c.ok && err != nil:
					t.Errorf("Digest: %v, want a digest", err)
				case !c.ok && (!errors.Is(err, roost.ErrDigest) || d != ""):
					t.Errorf("Digest = %q, %v; want none and ErrDigest", d, err)
				}
			})
		}
		t.Run("a link's target counts against the bytes", func(t *testing.T) {
			// The marker as a link, the one link a roost check takes, to a file beside the layout.
			dir := made(t, tracked)
			if err := os.Rename(filepath.Join(dir, "roost.yaml"), filepath.Join(dir, "marker.yaml")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("marker.yaml", filepath.Join(dir, "roost.yaml")); err != nil {
				t.Fatal(err)
			}
			for _, c := range []struct {
				bytes int64
				ok    bool
			}{{69 + int64(len("marker.yaml")), true}, {69 + int64(len("marker.yaml")) - 1, false}} {
				restore := roost.SetDigestLimits(entries, depth, c.bytes)
				r, err := roost.Open(dir)
				if err != nil {
					t.Fatal(err)
				}
				d, err := r.Digest()
				r.Close()
				restore()
				if c.ok != (err == nil) || !c.ok && (!errors.Is(err, roost.ErrDigest) || d != "") {
					t.Errorf("%d bytes: Digest = %q, %v; want taken: %v", c.bytes, d, err, c.ok)
				}
			}
		})
		t.Run("a file that is no longer a regular file, or the entry named, when opened is refused, never waited on",
			func(t *testing.T) {
				dir := made(t, tracked)
				if err := syscall.Mkfifo(filepath.Join(dir, "machines", "HUNTER2.yaml"), 0o600); err != nil {
					t.Fatal(err)
				}
				r, err := roost.Open(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				if err := roost.FileSum(r, "machines/HUNTER2.yaml"); err == nil || strings.Contains(err.Error(), "HUNTER2") {
					t.Errorf("the hash of a FIFO = %v, want it refused, quoting no name", err)
				}
				if err := os.Symlink("m.yaml", filepath.Join(dir, "machines", "linked.yaml")); err != nil {
					t.Fatal(err)
				}
				if err := roost.FileSum(r, "machines/linked.yaml"); err == nil {
					t.Error("the hash of a link to a file was taken, want it refused as not the entry named")
				}
				if err := roost.FileSum(r, "machines/m.yaml"); err != nil {
					t.Errorf("the hash of a file = %v, want it taken", err)
				}
			})
		t.Run("a special file is refused, never read, in words that quote nothing", func(t *testing.T) {
			dir := made(t, tracked)
			if err := syscall.Mkfifo(filepath.Join(dir, "machines", "HUNTER2.yaml"), 0o600); err != nil {
				t.Fatal(err)
			}
			r, err := roost.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			d, err := r.Digest()
			if !errors.Is(err, roost.ErrLayout) || d != "" || strings.Contains(err.Error(), "HUNTER2") {
				t.Errorf("Digest = %q, %v; want none and the layout's refusal, quoting no name", d, err)
			}
		})
	})
}
