// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
)

// store writes files into root, each a new file made through the root, so none can land outside the roost. Where it
// cannot write them all, for an error, for ctx ending, which it asks before each file and is ErrInterrupted, or for a
// panic, it removes what it made and nothing else, the directories it made last, so a roost is left as it was found. A
// removal that fails makes the error ErrLeft, wrapping why it stopped.
func store(ctx context.Context, root *os.Root, files []file) (err error) {
	var made []string
	whole := false
	defer func() {
		if whole {
			return
		}
		left := false
		for _, p := range slices.Backward(made) {
			left = root.Remove(p) != nil || left
		}
		if left && err != nil {
			err = fmt.Errorf("%w: %w", ErrLeft, err)
		}
	}()
	for _, f := range files {
		if ctx.Err() != nil {
			return ErrInterrupted
		}
		if err := mkdirs(root, path.Dir(f.path), &made); err != nil {
			return err
		}
		out, err := root.OpenFile(f.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
		if err != nil {
			return ErrWrite
		}
		made = append(made, f.path)
		if _, err := out.Write(f.data); err != nil {
			out.Close()
			return ErrWrite
		}
		if err := out.Close(); err != nil {
			return ErrWrite
		}
	}
	whole = true
	return nil
}

// mkdirs makes the directory dir and each above it that is not there, noting each it made, in the order it made them.
func mkdirs(root *os.Root, dir string, made *[]string) error {
	at := ""
	for _, seg := range strings.Split(dir, "/") {
		at = path.Join(at, seg)
		switch fi, err := root.Lstat(at); {
		case err == nil && fi.IsDir():
		case err == nil:
			return ErrWrite
		case !errors.Is(err, fs.ErrNotExist):
			return ErrWrite
		default:
			if err := root.Mkdir(at, 0o750); err != nil {
				return ErrWrite
			}
			*made = append(*made, at)
		}
	}
	return nil
}
