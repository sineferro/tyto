// SPDX-License-Identifier: BSD-3-Clause

package marker_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/version"
)

// Off UTC and off the second, so both have to be normalised away.
var created = time.Date(2026, 12, 1, 10, 0, 0, 500_000_000, time.FixedZone("CET", 3600))

func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

func TestCreate(t *testing.T) {
	t.Run("one JSON line, 0600 whatever the umask", func(t *testing.T) {
		old := syscall.Umask(0)
		defer syscall.Umask(old)
		for tool, name := range map[marker.Tool]string{
			marker.Capture: "tyto capture", marker.Record: "tyto record",
			marker.Fixtures: "tyto fixtures", marker.Sanitize: "tyto sanitize",
		} {
			dir := t.TempDir()
			if err := marker.Create(dir, tool, 3, created); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			path := filepath.Join(dir, marker.Name)
			info, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
				t.Fatalf("%s: mode %v, want a regular file 0600", name, info.Mode())
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(data), "\n") != 1 || !strings.HasSuffix(string(data), "\n") {
				t.Fatalf("%s: content %q, want one line ending in a newline", name, data)
			}
			var got map[string]any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{"unsanitized": 1.0, "tool": name + " " + version.String(), "format": 3.0,
				"created": "2026-12-01T09:00:00Z"}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("marker %v, want %v", got, want)
			}
		}
	})
	for name, c := range map[string]struct {
		tool    marker.Tool
		prepare func(dir string) error
	}{
		"a tool left unset": {marker.Tool{}, func(string) error { return nil }},
		"a directory in use": {marker.Capture,
			func(dir string) error { return os.WriteFile(filepath.Join(dir, "capture.json"), nil, 0o600) }},
		"a second marker": {marker.Capture, func(dir string) error { return marker.Create(dir, marker.Capture, 1, created) }},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			dir := t.TempDir()
			if err := c.prepare(dir); err != nil {
				t.Fatal(err)
			}
			before := entries(t, dir)
			if err := marker.Create(dir, c.tool, 1, created); err == nil {
				t.Fatal("Create = nil, want a refusal")
			}
			if after := entries(t, dir); !slices.Equal(after, before) {
				t.Fatalf("a refused Create changed the directory: %v, then %v", before, after)
			}
		})
	}
}

func mustMkdir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func mustMark(t *testing.T, dir string) string {
	t.Helper()
	if err := marker.Create(mustMkdir(t, dir), marker.Capture, 1, created); err != nil {
		t.Fatal(err)
	}
	return dir
}

func mustLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestPresent(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(t *testing.T, tmp string) string // returns the root to check
		want  bool
	}{
		"at the root": {func(t *testing.T, tmp string) string { return mustMark(t, filepath.Join(tmp, "r")) }, true},
		"deep below": {func(t *testing.T, tmp string) string {
			mustMark(t, filepath.Join(tmp, "r", "a", "b", "c"))
			return filepath.Join(tmp, "r")
		}, true},
		"in a hidden directory": {func(t *testing.T, tmp string) string {
			mustMark(t, filepath.Join(tmp, "r", ".cache"))
			return filepath.Join(tmp, "r")
		}, true},
		"through a symlinked root": {func(t *testing.T, tmp string) string {
			mustMark(t, filepath.Join(tmp, "real"))
			mustLink(t, filepath.Join(tmp, "real"), filepath.Join(tmp, "link"))
			return filepath.Join(tmp, "link")
		}, true},
		"a symlink by that name, dangling": {func(t *testing.T, tmp string) string {
			mustLink(t, filepath.Join(tmp, "nowhere"), filepath.Join(mustMkdir(t, filepath.Join(tmp, "r")), marker.Name))
			return filepath.Join(tmp, "r")
		}, true},
		"nowhere": {func(t *testing.T, tmp string) string { return mustMkdir(t, filepath.Join(tmp, "r", "a", "b")) }, false},
		"a symlink below, to a marked tree": {func(t *testing.T, tmp string) string {
			mustMark(t, filepath.Join(tmp, "marked"))
			mustLink(t, filepath.Join(tmp, "marked"), filepath.Join(mustMkdir(t, filepath.Join(tmp, "r")), "link"))
			return filepath.Join(tmp, "r")
		}, false},
		"another case": {func(t *testing.T, tmp string) string {
			dir := mustMkdir(t, filepath.Join(tmp, "r"))
			if err := os.WriteFile(filepath.Join(dir, "unsanitized"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return dir
		}, false},
		"a directory of that name": {func(t *testing.T, tmp string) string {
			mustMkdir(t, filepath.Join(tmp, "r", marker.Name))
			return filepath.Join(tmp, "r")
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			root := c.setup(t, t.TempDir())
			got, err := marker.Present(os.DirFS(root))
			if err != nil || got != c.want {
				t.Fatalf("Present = %v, %v; want %v", got, err, c.want)
			}
		})
	}
	t.Run("refuses a root that does not exist", func(t *testing.T) {
		if _, err := marker.Present(os.DirFS(filepath.Join(t.TempDir(), "absent"))); err == nil {
			t.Fatal("Present = nil error, want one")
		}
	})
	t.Run("refuses a directory it cannot read", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads any directory")
		}
		root := t.TempDir()
		shut := mustMkdir(t, filepath.Join(root, "shut"))
		if err := os.Chmod(shut, 0); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(shut, 0o700)
		if got, err := marker.Present(os.DirFS(root)); err == nil {
			t.Fatalf("Present = %v, nil; want an error, since the marker could be inside", got)
		}
	})
}

func TestAbove(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(t *testing.T, tmp string) string // returns the directory to check above
		want  bool
	}{
		"two levels up": {func(t *testing.T, tmp string) string {
			mustMark(t, filepath.Join(tmp, "up"))
			return mustMkdir(t, filepath.Join(tmp, "up", "a", "b"))
		}, true},
		"a symlink by that name, one level up": {func(t *testing.T, tmp string) string {
			mustLink(t, filepath.Join(tmp, "nowhere"), filepath.Join(tmp, marker.Name))
			return mustMkdir(t, filepath.Join(tmp, "a"))
		}, true},
		"only at the directory itself": {func(t *testing.T, tmp string) string { return mustMark(t, filepath.Join(tmp, "r")) },
			false},
		"a directory of that name above": {func(t *testing.T, tmp string) string {
			mustMkdir(t, filepath.Join(tmp, marker.Name))
			return mustMkdir(t, filepath.Join(tmp, "a"))
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := marker.Above(c.setup(t, t.TempDir()))
			if err != nil || got != c.want {
				t.Fatalf("Above = %v, %v; want %v", got, err, c.want)
			}
		})
	}
}

func TestCreateAt(t *testing.T) {
	dir := t.TempDir()
	writeFile := filepath.Join(dir, "out.dump")
	if err := os.WriteFile(writeFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := marker.Beside(writeFile)
	if at != writeFile+".UNSANITIZED" {
		t.Errorf("Beside = %s", at)
	}
	if err := marker.CreateAt(at, marker.Sanitize, 1, created); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(at)
	if err != nil || !strings.Contains(string(data), `"tool":"tyto sanitize `) {
		t.Errorf("the marker beside holds %q (%v)", data, err)
	}
	if err := marker.CreateAt(at, marker.Sanitize, 1, created); err == nil {
		t.Error("a marker written over another")
	}
	if err := marker.CreateAt(filepath.Join(dir, "m"), marker.Tool{}, 1, created); err == nil {
		t.Error("a marker of no tool")
	}
}

func TestReplace(t *testing.T) {
	dir := t.TempDir()
	at := filepath.Join(dir, marker.Name)
	if err := marker.CreateAt(at, marker.Fixtures, 1, created); err != nil {
		t.Fatal(err)
	}
	t.Run("the marker is rewritten in one step, and nothing is left beside it", func(t *testing.T) {
		if err := marker.Replace(at, marker.Sanitize, 1, created); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(at)
		if err != nil || !strings.Contains(string(data), `"tool":"tyto sanitize `) {
			t.Errorf("the marker holds %q (%v), want the new tool's", data, err)
		}
		if got := entries(t, dir); !slices.Equal(got, []string{marker.Name}) {
			t.Errorf("the directory holds %q, want the marker alone", got)
		}
	})
	t.Run("a replacement that cannot be written leaves the marker as it was", func(t *testing.T) {
		before, err := os.ReadFile(at)
		if err != nil {
			t.Fatal(err)
		}
		if err := marker.Replace(at, marker.Tool{}, 1, created); err == nil {
			t.Error("a marker of no tool replaced the old one")
		}
		if after, err := os.ReadFile(at); err != nil || string(after) != string(before) {
			t.Errorf("the marker became %q (%v)", after, err)
		}
	})
	t.Run("a replacement that cannot be renamed into place leaves nothing beside it", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, marker.Name, "held"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := marker.Replace(filepath.Join(dir, marker.Name), marker.Sanitize, 1, created); err == nil {
			t.Error("a marker replaced a directory")
		}
		if got := entries(t, dir); !slices.Equal(got, []string{marker.Name}) {
			t.Errorf("the directory holds %q, want what was there alone", got)
		}
	})
}
