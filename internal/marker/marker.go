// SPDX-License-Identifier: BSD-3-Clause

package marker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/version"
)

// Name is the marker file's name.
const Name = "UNSANITIZED"

// Tool is one of the tools that write raw output. Its name is unexported so no other can be made;
// only the zero value is left to refuse.
type Tool struct{ name string }

// The values are ids that no command line spells: one tool may write its marker under several verbs.
var (
	Capture  = Tool{"tyto capture"}
	Record   = Tool{"tyto record"}
	Fixtures = Tool{"tyto fixtures"}
	Sanitize = Tool{"tyto sanitize"}
)

// Name is the tool as its outputs record it: its name and the version of this build.
func (t Tool) Name() string { return t.name + " " + version.String() }

// Create writes the marker into dir, which must be empty: the marker is the first file there.
func Create(dir string, tool Tool, format int, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("marker: %s is not empty", dir)
	}
	return CreateAt(filepath.Join(dir, Name), tool, format, now)
}

// Beside is where the marker of an output that is one file stands: beside it, its name and the marker's.
func Beside(file string) string { return file + "." + Name }

// CreateAt writes a marker as a new file at path: the marker of a directory that is not empty, which has lost
// it, or one beside a file.
func CreateAt(path string, tool Tool, format int, now time.Time) error {
	if tool == (Tool{}) {
		return errors.New("marker: no tool named")
	}
	line, err := json.Marshal(struct {
		Unsanitized int    `json:"unsanitized"`
		Tool        string `json:"tool"`
		Format      int    `json:"format"`
		Created     string `json:"created"`
	}{1, tool.Name(), format, now.UTC().Format(time.RFC3339)})
	if err != nil {
		return err
	}
	return atrest.WriteFile(path, append(line, '\n'))
}

// Replace writes a marker over the one at path in one step: the new one is written beside it and renamed over it, so
// what it marks is never unmarked. A marker that cannot be written leaves the old one as it was.
func Replace(path string, tool Tool, format int, now time.Time) error {
	next := path + ".next"
	if err := CreateAt(next, tool, format, now); err != nil {
		return err
	}
	if err := os.Rename(next, path); err != nil {
		_ = os.Remove(next)
		return err
	}
	return nil
}

// Marks says whether an entry is the marker: anything by its name but a directory, so a symlink
// counts without being followed.
func Marks(e fs.DirEntry) bool { return e.Name() == Name && !e.IsDir() }

// Present reports whether the root of fsys, or any directory below it, carries the marker.
func Present(fsys fs.FS) (bool, error) {
	found := false
	err := fs.WalkDir(fsys, ".", func(_ string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if Marks(e) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found, err
}

// Above reports whether any directory above dir, an absolute path, carries the marker.
func Above(dir string) (bool, error) {
	for parent := filepath.Dir(dir); parent != dir; dir, parent = parent, filepath.Dir(parent) {
		info, err := os.Lstat(filepath.Join(parent, Name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if Marks(fs.FileInfoToDirEntry(info)) {
			return true, nil
		}
	}
	return false, nil
}
