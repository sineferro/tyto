// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/roost"
)

// captureDigest is the digest of the roost's sanitized capture name, or the error it is refused with.
func captureDigest(t *testing.T, dir, name string) (string, error) {
	t.Helper()
	r, err := roost.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	return r.CaptureDigest(name)
}

// lined is the digest of files, a path and its content each, in the form a sanitize report's outputSha256 has.
func lined(files map[string]string) string {
	var lines []string
	for name, body := range files {
		lines = append(lines, fmt.Sprintf("%s\x00%x\n", name, sha256.Sum256([]byte(body))))
	}
	slices.Sort(lines)
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(strings.Join(lines, ""))))
}

func TestCaptureDigest(t *testing.T) {
	t.Run("T-ROOST-072", func(t *testing.T) {
		const at = "captures/sanitized/c/"
		content := map[string]string{"capture.json": "{}", "crawl/a.json": "a", "crawl/b/c.json": "c", "crawl/b/d": ""}
		holding := func(t *testing.T) string {
			t.Helper()
			files := map[string]string{"captures/sanitized/other/capture.json": "other", "families/f.yaml": "family"}
			for name, body := range content {
				files[at+name] = body
			}
			return made(t, files)
		}
		t.Run("it is the hash of the sorted lines of each file's path and hash, as a report gives it", func(t *testing.T) {
			if got, err := captureDigest(t, holding(t), "c"); err != nil || got != lined(content) {
				t.Errorf("CaptureDigest = %q, %v; want %s", got, err, lined(content))
			}
		})
		for _, c := range []struct {
			name   string
			change func(dir string) error
			moves  bool
		}{
			{"a file's content", func(dir string) error { return os.WriteFile(dir+"/"+at+"crawl/b/c.json", []byte("C"), 0o644) },
				true},
			{"a file's name", func(dir string) error { return os.Rename(dir+"/"+at+"crawl/a.json", dir+"/"+at+"crawl/e.json") },
				true},
			{"a file moved to another directory", func(dir string) error {
				return os.Rename(dir+"/"+at+"crawl/b/d", dir+"/"+at+"crawl/d")
			}, true},
			{"an empty file added", func(dir string) error { return os.WriteFile(dir+"/"+at+"e", nil, 0o644) }, true},
			{"an empty directory added", func(dir string) error { return os.Mkdir(dir+"/"+at+"empty", 0o755) }, false},
			{"a file's mode", func(dir string) error { return os.Chmod(dir+"/"+at+"crawl/a.json", 0o600) }, false},
			{"another capture", func(dir string) error {
				return os.WriteFile(dir+"/captures/sanitized/other/capture.json", []byte("edited"), 0o644)
			}, false},
			{"the roost's own files", func(dir string) error { return os.WriteFile(dir+"/families/f.yaml", []byte("x"), 0o644) },
				false},
		} {
			t.Run(c.name, func(t *testing.T) {
				dir := holding(t)
				if err := c.change(dir); err != nil {
					t.Fatal(err)
				}
				got, err := captureDigest(t, dir, "c")
				if err != nil || (got != lined(content)) != c.moves {
					t.Errorf("CaptureDigest = %q, %v; want it moved: %v", got, err, c.moves)
				}
			})
		}
		refusedAs := func(t *testing.T, dir, name string, want error) {
			t.Helper()
			d, err := captureDigest(t, dir, name)
			if !errors.Is(err, want) || d != "" || strings.Contains(err.Error(), "HUNTER2") {
				t.Errorf("CaptureDigest(%q) = %q, %v; want none and %v, quoting no name", name, d, err, want)
			}
		}
		t.Run("a link in it is refused, not followed", func(t *testing.T) {
			dir := holding(t)
			if err := os.Symlink("../../other/capture.json", dir+"/"+at+"crawl/HUNTER2.json"); err != nil {
				t.Fatal(err)
			}
			refusedAs(t, dir, "c", roost.ErrLayout)
		})
		t.Run("a special file is refused, never read", func(t *testing.T) {
			dir := holding(t)
			if err := syscall.Mkfifo(dir+"/"+at+"crawl/HUNTER2", 0o600); err != nil {
				t.Fatal(err)
			}
			refusedAs(t, dir, "c", roost.ErrLayout)
		})
		t.Run("a name that is not one capture's is refused", func(t *testing.T) {
			for _, name := range []string{"", ".", "..", "../sanitized/c", "c/crawl", "-c"} {
				refusedAs(t, holding(t), name, roost.ErrLayout)
			}
		})
		t.Run("a capture the roost does not hold, or that is a link, is refused", func(t *testing.T) {
			dir := holding(t)
			if err := os.Symlink("c", dir+"/captures/sanitized/linked"); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"absent", "linked"} {
				if d, err := captureDigest(t, dir, name); err == nil || d != "" {
					t.Errorf("CaptureDigest(%q) = %q, want it refused", name, d)
				}
			}
		})
		// content is 6 entries, 4 files and 2 directories, and 4 bytes.
		const entries, bytes = 6, int64(4)
		for _, c := range []struct {
			name    string
			entries int
			bytes   int64
			ok      bool
		}{
			{"at every bound", entries, bytes, true},
			{"an entry past the bound", entries - 1, bytes, false},
			{"a byte past the bound", entries, bytes - 1, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				defer roost.SetCaptureLimits(c.entries, c.bytes)()
				d, err := captureDigest(t, holding(t), "c")
				switch {
				case c.ok && (err != nil || d != lined(content)):
					t.Errorf("CaptureDigest = %q, %v; want %s", d, err, lined(content))
				case !c.ok && (!errors.Is(err, roost.ErrDigest) || d != ""):
					t.Errorf("CaptureDigest = %q, %v; want none and ErrDigest", d, err)
				}
			})
		}
	})
}
