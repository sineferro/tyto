// SPDX-License-Identifier: BSD-3-Clause

//go:build unix

// Package unmark removes the marker that says a directory holds raw data.
package unmark

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/marker"
)

func refuse(err error) error {
	return &exit.Error{Kind: exit.Internal, Err: err}
}

// Remove removes the marker at dir's root: whatever entry of that name is not a directory, the
// symlink itself and never its target. It unlinks, so a directory swapped in is never removed.
func Remove(dir string) error {
	if dir == "" {
		return refuse(errors.New("no directory named"))
	}
	path := filepath.Join(dir, marker.Name)
	if err := syscall.Unlink(path); err != nil {
		return refuse(&fs.PathError{Op: "unlink", Path: path, Err: err})
	}
	return nil
}

// Beside removes the marker beside file, an output that is one file: whatever entry of that name is not a directory,
// the symlink itself and never its target.
func Beside(file string) error {
	if file == "" {
		return refuse(errors.New("no file named"))
	}
	path := marker.Beside(file)
	if err := syscall.Unlink(path); err != nil {
		return refuse(&fs.PathError{Op: "unlink", Path: path, Err: err})
	}
	return nil
}

// RemoveFrom is Remove for the directory dir is open on, whatever path now names it, so a caller that read the
// directory removes the marker of that directory and no other.
func RemoveFrom(dir *os.File) error {
	if dir == nil {
		return refuse(errors.New("no directory given"))
	}
	if err := unix.Unlinkat(int(dir.Fd()), marker.Name, 0); err != nil {
		return refuse(&fs.PathError{Op: "unlinkat", Path: marker.Name, Err: err})
	}
	return nil
}
