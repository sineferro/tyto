// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/marker"
)

func notUnmarked(err error) error {
	return &exit.Error{Kind: exit.Internal, Err: err}
}

// unmark removes the marker at dir's root.
func unmark(dir string) error {
	if dir == "" {
		return notUnmarked(errors.New("no directory named"))
	}
	return unlink(filepath.Join(dir, marker.Name))
}

// unmarkBeside removes the marker beside file, an output that is one file.
func unmarkBeside(file string) error {
	if file == "" {
		return notUnmarked(errors.New("no file named"))
	}
	return unlink(marker.Beside(file))
}

// unlink removes whatever entry path names that is not a directory, the symlink itself and never its target. It unlinks,
// so a directory swapped in is never removed.
func unlink(path string) error {
	if err := unix.Unlink(path); err != nil {
		return notUnmarked(&fs.PathError{Op: "unlink", Path: path, Err: err})
	}
	return nil
}

// unmarkHeld is unmark for the directory dir is open on, whatever path now names it, so a caller that read the
// directory removes the marker of that directory and no other.
func unmarkHeld(dir *os.File) error {
	if dir == nil {
		return notUnmarked(errors.New("no directory given"))
	}
	if err := unix.Unlinkat(int(dir.Fd()), marker.Name, 0); err != nil {
		return notUnmarked(&fs.PathError{Op: "unlinkat", Path: marker.Name, Err: err})
	}
	return nil
}
