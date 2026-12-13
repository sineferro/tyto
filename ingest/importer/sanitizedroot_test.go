// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/marker"
)

// heldRoost is a directory holding a sanitized capture, name "cap", where a roost keeps one, and the directory it was
// made in, for a link to lead to.
func heldRoost(t *testing.T) (roostDir, capDir string) {
	t.Helper()
	capDir = crawlOf(t, "", markedFamily, native(root, serviceRoot), native(root+"/Systems", `{}`))
	roostDir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(roostDir, "captures", "sanitized"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(capDir, filepath.Join(roostDir, "captures", "sanitized", "cap")); err != nil {
		t.Fatal(err)
	}
	return roostDir, filepath.Join(roostDir, "captures", "sanitized", "cap")
}

func openRoost(t *testing.T, dir string) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

// importedRoot is ImportRoot, bounded so that a read that waits for a writer fails the test.
func importedRoot(t *testing.T, r *os.Root, name string) (s *importer.Store, rep importer.Report, err error) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s, rep, err = importer.ImportRoot(r, name, byMarked())
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("ImportRoot of %q waits", name)
	}
	return s, rep, err
}

func TestImportRoot(t *testing.T) {
	t.Run("a capture the roost holds is the one Import reads of its directory", func(t *testing.T) {
		dir, capDir := heldRoost(t)
		got, rep, err := importedRoot(t, openRoost(t, dir), "cap")
		if err != nil {
			t.Fatalf("ImportRoot = %v", err)
		}
		want, wantRep := imported(t, capDir, byMarked())
		if !reflect.DeepEqual(got.Resources(), want.Resources()) || got.Family() != want.Family() ||
			!reflect.DeepEqual(rep, wantRep) || len(got.Resources()) != 2 || rep.Read == 0 {
			t.Errorf("ImportRoot holds %d resources, report %+v; Import %d, %+v", len(got.Resources()), rep,
				len(want.Resources()), wantRep)
		}
	})
	t.Run("a capture the roost does not hold is absent, however much of the path is missing", func(t *testing.T) {
		held, _ := heldRoost(t)
		bare := t.TempDir()
		onlyCaptures := t.TempDir()
		if err := os.Mkdir(filepath.Join(onlyCaptures, "captures"), 0o750); err != nil {
			t.Fatal(err)
		}
		for name, c := range map[string]struct{ dir, name string }{
			"no captures directory": {bare, "cap"}, "no sanitized directory": {onlyCaptures, "cap"},
			"no such name": {held, "other"},
		} {
			if _, _, err := importedRoot(t, openRoost(t, c.dir), c.name); !errors.Is(err, importer.ErrAbsent) {
				t.Errorf("%s: ImportRoot = %v, want absent", name, err)
			}
		}
	})
	t.Run("a name, a link or a shape that is not a capture directory is refused, and followed nowhere", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			place func(t *testing.T, dir, capDir string) (name string)
			want  error
		}{
			{"a name with a slash", func(*testing.T, string, string) string { return "../sanitized/cap" }, importer.ErrMalformed},
			{"a name of dots", func(t *testing.T, dir, _ string) string { return ".." }, importer.ErrMalformed},
			{"no name", func(t *testing.T, dir, _ string) string { return "" }, importer.ErrMalformed},
			{"a name that is a link to a capture", func(t *testing.T, dir, capDir string) string {
				symlink(t, capDir, filepath.Join(dir, "captures", "sanitized", "link"))
				return "link"
			}, importer.ErrMalformed},
			{"a name that is a link to a capture beside the roost", func(t *testing.T, dir, capDir string) string {
				out := filepath.Join(t.TempDir(), "elsewhere")
				if err := os.Rename(capDir, out); err != nil {
					t.Fatal(err)
				}
				symlink(t, out, capDir)
				return "cap"
			}, importer.ErrMalformed},
			{"a sanitized directory that is a link out of the roost", func(t *testing.T, dir, _ string) string {
				out := filepath.Join(t.TempDir(), "sanitized")
				if err := os.Rename(filepath.Join(dir, "captures", "sanitized"), out); err != nil {
					t.Fatal(err)
				}
				symlink(t, out, filepath.Join(dir, "captures", "sanitized"))
				return "cap"
			}, importer.ErrMalformed},
			{"a captures directory that is a link", func(t *testing.T, dir, _ string) string {
				out := filepath.Join(t.TempDir(), "captures")
				if err := os.Rename(filepath.Join(dir, "captures"), out); err != nil {
					t.Fatal(err)
				}
				symlink(t, out, filepath.Join(dir, "captures"))
				return "cap"
			}, importer.ErrMalformed},
			{"a file in its place", func(t *testing.T, dir, capDir string) string {
				if err := os.RemoveAll(capDir); err != nil {
					t.Fatal(err)
				}
				writeMarker(t, capDir, []byte("x"))
				return "cap"
			}, importer.ErrMalformed},
			{"a FIFO in its place", func(t *testing.T, dir, capDir string) string {
				if err := os.RemoveAll(capDir); err != nil {
					t.Fatal(err)
				}
				if err := syscall.Mkfifo(capDir, 0o600); err != nil {
					t.Fatal(err)
				}
				return "cap"
			}, importer.ErrMalformed},
			{"a capture with its marker", func(t *testing.T, dir, capDir string) string {
				writeMarker(t, filepath.Join(capDir, marker.Name), []byte(markerLine))
				return "cap"
			}, importer.ErrUnsanitized},
		} {
			t.Run(c.name, func(t *testing.T) {
				dir, capDir := heldRoost(t)
				name := c.place(t, dir, capDir)
				s, _, err := importedRoot(t, openRoost(t, dir), name)
				if !errors.Is(err, c.want) || s != nil {
					t.Fatalf("ImportRoot = a store %v, %v; want refused with %v", s != nil, err, c.want)
				}
				if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), canary) {
					t.Errorf("the refusal quotes a path or the input: %q", err)
				}
			})
		}
	})
}

// FuzzImportRoot reads a roost holding one capture, a link to it and a FIFO, by whatever name: only the capture's own name
// reads, and no other waits or quotes a path.
func FuzzImportRoot(f *testing.F) {
	capDir := crawlOf(f, "", markedFamily, native(root, serviceRoot), native(root+"/Systems", `{}`))
	dir := f.TempDir()
	sanitizedDir := filepath.Join(dir, "captures", "sanitized")
	if err := os.MkdirAll(sanitizedDir, 0o750); err != nil {
		f.Fatal(err)
	}
	if err := os.Rename(capDir, filepath.Join(sanitizedDir, "cap")); err != nil {
		f.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(sanitizedDir, "cap"), filepath.Join(sanitizedDir, "link")); err != nil {
		f.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(sanitizedDir, "pipe"), 0o600); err != nil {
		f.Fatal(err)
	}
	for _, seed := range []string{"cap", "link", "pipe", "", ".", "..", "cap/", "../sanitized/cap", "a/b", "cap\x00", "other",
		"CAP", "captures", "/cap"} {
		f.Add(seed)
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { r.Close() })
	f.Fuzz(func(t *testing.T, name string) {
		s, _, err := importer.ImportRoot(r, name, byMarked())
		if err == nil {
			if name != "cap" || s == nil || len(s.Resources()) != 2 {
				t.Fatalf("read %q: %v", name, s)
			}
			return
		}
		if s != nil || strings.Contains(err.Error(), dir) {
			t.Fatalf("refused %q with a store, or quoting the path: %v", name, err)
		}
		if name == "cap" {
			t.Fatalf("refused its own capture: %v", err)
		}
	})
}

func symlink(t *testing.T, target, at string) {
	t.Helper()
	if err := os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
}
