// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
)

// layout is every file a tree holds, by path. A segment of "*" is any id, and "*.yaml" an id and its extension.
var layout = [][]string{
	{"topology.yaml"}, {"hardware.yaml"}, {"divergences.yaml"}, {"states.yaml"}, {"firmware-steps.yaml"},
	{"images.yaml"}, {"bundles", "*.yaml"},
	{"controllers", "*", "*.yaml"}, {"emulation", "*.yaml"},
}

// errEntries is a listing that takes the walk past maxEntries.
var errEntries = errors.New("platform: more entries than allowed")

// stray refuses the first entry of the tree the layout does not name, a controller the topology does not list, and a
// tree of more than maxEntries entries. A name that starts with a dot is skipped, and does not count.
func (r *reader) stray(controllers map[string]Controller) error {
	left := maxEntries
	return fs.WalkDir(capped{r.fsys, &left}, ".", func(name string, d fs.DirEntry, err error) error {
		path, listed := strings.Split(name, "/"), true
		switch {
		case len(path) == 2 && path[0] == "controllers":
			_, listed = controllers[path[1]]
		case len(path) == 2 && path[0] == "emulation":
			_, listed = controllers[strings.TrimSuffix(path[1], ".yaml")]
		}
		switch {
		case errors.Is(err, errEntries):
			return fmt.Errorf("platform: %s %w: more entries than allowed", name, ErrTooLarge)
		case err != nil:
			return fmt.Errorf("platform: %s %w", name, ErrRead)
		case name == ".":
		case strings.HasPrefix(d.Name(), "."):
			if d.IsDir() {
				return fs.SkipDir
			}
		case !named(path, d.IsDir()):
			return fmt.Errorf("platform: %s %w: an entry outside the layout", name, ErrMalformed)
		case !listed:
			return fmt.Errorf("platform: %s %w: a controller the topology does not list", name, ErrMalformed)
		}
		return nil
	})
}

// capped lists a directory for a walk, sorted, a few entries at a time, so that no listing reads past what is left.
type capped struct {
	fs.FS
	left *int
}

func (c capped) Stat(name string) (fs.FileInfo, error) { return fs.Stat(c.FS, name) }

func (c capped) ReadDir(name string) ([]fs.DirEntry, error) {
	f, err := c.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	d, ok := f.(fs.ReadDirFile)
	if !ok {
		return nil, fs.ErrInvalid
	}
	var out []fs.DirEntry
	for {
		es, err := d.ReadDir(64)
		for _, e := range es {
			if !strings.HasPrefix(e.Name(), ".") {
				if *c.left--; *c.left < 0 {
					return nil, errEntries
				}
			}
			out = append(out, e)
		}
		switch {
		case errors.Is(err, io.EOF):
			slices.SortFunc(out, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
			return out, nil
		case err != nil:
			return nil, err
		}
	}
}

// named reports whether the layout names a file at path, or a directory that holds one.
func named(path []string, dir bool) bool {
	for _, want := range layout {
		if len(path) > len(want) || !dir && len(path) < len(want) || dir && len(path) == len(want) {
			continue
		}
		fits := true
		for i, seg := range path {
			switch want[i] {
			case "*":
				fits = id.MatchString(seg)
			case "*.yaml":
				fits = strings.HasSuffix(seg, ".yaml") && id.MatchString(strings.TrimSuffix(seg, ".yaml"))
			default:
				fits = seg == want[i]
			}
			if !fits {
				break
			}
		}
		if fits {
			return true
		}
	}
	return false
}
