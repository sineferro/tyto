// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/sineferro/roost/format/marker"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/ingest/importer"
)

// markerLine is a marker whose contents carry the canary, which no refusal may echo.
const markerLine = `{"unsanitized": 1, "tool": "tyto capture ` + canary + `", "format": 1, "created": "2026-11-26T16:33:10Z"}` +
	"\n"

func writeMarker(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// markForms are the ways a marker stands: a file, or a symlink by the marker's name, dangling.
var markForms = []struct {
	name  string
	place func(t *testing.T, at string)
}{
	{"a file", func(t *testing.T, at string) { writeMarker(t, at, []byte(markerLine)) }},
	{"a dangling symlink", func(t *testing.T, at string) {
		if err := os.Symlink(filepath.Join(t.TempDir(), "absent"), at); err != nil {
			t.Fatal(err)
		}
	}},
}

// sound checks that the input imports with want resources.
func sound(t *testing.T, path string, want int) {
	t.Helper()
	soundBy(t, importer.Import, path, want)
}

// soundBy checks that read imports the input with want resources.
func soundBy(t *testing.T, read importing, path string, want int) {
	t.Helper()
	s, _, err := read(path, byMarked())
	if err != nil || s == nil || len(s.Resources()) != want {
		n := -1
		if s != nil {
			n = len(s.Resources())
		}
		t.Errorf("unmarked, the input was refused (%v) or imported %d resources, want %d", err, n, want)
	}
}

func TestRefusal(t *testing.T) {
	t.Run("T-REPLAY-208", func(t *testing.T) {
		machines.Each(t, nil, legMarked)
		recs := []rec{native(root, serviceRoot), native(root+"/Systems", `{}`)}
		dir := func(t *testing.T) string { return crawlOf(t, "", markedFamily, recs...) }
		// Each input imports unmarked, and is refused once a marker stands where the case puts it.
		for _, c := range []struct {
			name  string
			read  importing
			want  int
			input func(t *testing.T) string
			at    func(path string) string
		}{
			{"a directory's root", importer.Import, 2, dir, func(p string) string { return filepath.Join(p, marker.Name) }},
			{"below a directory's root", importer.Import, 2, dir, func(p string) string {
				return filepath.Join(p, "bodies", marker.Name)
			}},
			{"a directory's parent", importer.Import, 2, dir, func(p string) string {
				return filepath.Join(filepath.Dir(p), marker.Name)
			}},
			{"a directory's grandparent", importer.Import, 2, dir, func(p string) string {
				return filepath.Join(filepath.Dir(filepath.Dir(p)), marker.Name)
			}},
		} {
			for _, form := range markForms {
				t.Run(c.name+", "+form.name, func(t *testing.T) {
					path := c.input(t)
					soundBy(t, c.read, path, c.want)
					form.place(t, c.at(path))
					policy(t, checkRefusal(t, path, importer.ErrUnsanitized)(c.read(path, byMarked())))
				})
			}
		}
		for _, c := range []struct{ name, line string }{
			{"an empty marker", ""}, {"a marker of garbage", "\x00\xff" + canary}, {"a marker of a mebibyte",
				string(bytes.Repeat([]byte("{"+canary+"}"), 1<<20/14+1))},
		} {
			t.Run(c.name, func(t *testing.T) {
				path := dir(t)
				sound(t, path, len(recs))
				writeMarker(t, filepath.Join(path, marker.Name), []byte(c.line))
				policy(t, refused(t, path, byMarked(), importer.ErrUnsanitized))
			})
		}
		t.Run("a symlinked directory whose target is marked", func(t *testing.T) {
			path := dir(t)
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(path, link); err != nil {
				t.Fatal(err)
			}
			sound(t, link, len(recs))
			writeMarker(t, filepath.Join(path, marker.Name), []byte(markerLine))
			policy(t, refused(t, link, byMarked(), importer.ErrUnsanitized))
		})
		// The marker is the first thing read: a marked input is refused as raw whatever else is wrong with it.
		t.Run("before a directory's format", func(t *testing.T) {
			path := dir(t)
			writeMarker(t, filepath.Join(path, "capture.json"), []byte("not a capture "+canary))
			refused(t, path, byMarked(), importer.ErrMalformed)
			writeMarker(t, filepath.Join(path, marker.Name), []byte(markerLine))
			policy(t, refused(t, path, byMarked(), importer.ErrUnsanitized))
		})
	})
}

// A directory the import cannot read is refused, never taken as unmarked; every directory reader walks it alike.
func TestUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory of mode 0")
	}
	closeDir := func(rel string) func(t *testing.T, path string) {
		return func(t *testing.T, path string) {
			closed := filepath.Join(path, rel)
			if err := os.Mkdir(closed, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(closed, 0o700) })
		}
	}
	for _, c := range []struct {
		name  string
		read  importing
		input func(t *testing.T) string
		want  int
		close func(t *testing.T, path string)
	}{
		{"a capture directory", importer.Import, func(t *testing.T) string {
			return crawlOf(t, "", markedFamily, native(root, serviceRoot))
		}, 1, closeDir("closed")},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := c.input(t)
			soundBy(t, c.read, path, c.want)
			c.close(t, path)
			checkRefusal(t, path, importer.ErrMalformed)(c.read(path, byMarked()))
		})
	}
}

// The marker is looked for beside and above the path given, as well as the path it resolves to, alike for every reader.
func TestMarkerOnTheGivenPath(t *testing.T) {
	recs := []rec{native(root, serviceRoot), native(root+"/Systems", `{}`)}
	above := func(link string) string { return filepath.Join(filepath.Dir(link), marker.Name) }
	for _, c := range []struct {
		name   string
		target func(t *testing.T) string
		at     func(link string) string
		read   importing
		want   int
	}{
		{"above a symlinked directory", func(t *testing.T) string { return crawlOf(t, "", markedFamily, recs...) },
			above, importer.Import, len(recs)},
	} {
		t.Run(c.name, func(t *testing.T) {
			link := filepath.Join(t.TempDir(), "given", "input")
			if err := os.Mkdir(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(c.target(t), link); err != nil {
				t.Fatal(err)
			}
			soundBy(t, c.read, link, c.want)
			writeMarker(t, c.at(link), []byte(markerLine))
			policy(t, checkRefusal(t, link, importer.ErrUnsanitized)(c.read(link, byMarked())))
		})
	}
}

// A directory by the marker's name above an input, a directory or a file, is no marker.
func TestMarkerNamedDirectoryAbove(t *testing.T) {
	recs := []rec{native(root, serviceRoot), native(root+"/Systems", `{}`)}
	for _, c := range []struct {
		name  string
		input func(t *testing.T) string
		read  importing
		want  int
	}{
		{"a capture directory", func(t *testing.T) string { return crawlOf(t, "", markedFamily, recs...) },
			importer.Import, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := c.input(t)
			if err := os.Mkdir(filepath.Join(filepath.Dir(filepath.Dir(path)), marker.Name), 0o700); err != nil {
				t.Fatal(err)
			}
			soundBy(t, c.read, path, c.want)
		})
	}
}
