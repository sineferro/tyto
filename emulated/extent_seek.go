// SPDX-License-Identifier: BSD-3-Clause

//go:build linux || darwin || freebsd

package emulated

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// extent is the first stretch of f in [from, to) that its file system holds data for, empty at to where all of it is a hole,
// and the whole of it where the file system does not tell.
func extent(f *os.File, from, to int64) (start, end int64) {
	start, err := f.Seek(from, unix.SEEK_DATA)
	if errors.Is(err, unix.ENXIO) {
		return to, to
	}
	if err != nil || start < from {
		return from, to
	}
	if end, err = f.Seek(start, unix.SEEK_HOLE); err != nil || end <= start {
		end = to
	}
	return min(start, to), min(end, to)
}
