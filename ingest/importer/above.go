// SPDX-License-Identifier: BSD-3-Clause

package importer

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"

	"github.com/sineferro/tyto/internal/marker"
)

// markedAbove says whether a directory above the one in is open on carries the marker. It climbs from in itself, a
// handle at a time, so the directories it looks in are those above what is read through in, whatever their paths
// now name; it stops at the directory that is its own parent.
func markedAbove(in *os.Root) (bool, error) {
	f, err := in.Open(".")
	if err != nil {
		return false, err
	}
	defer f.Close()
	cur, owned := int(f.Fd()), -1
	defer func() {
		if owned >= 0 {
			unix.Close(owned)
		}
	}()
	var st unix.Stat_t
	if err := unix.Fstat(cur, &st); err != nil {
		return false, err
	}
	for {
		parent, err := unix.Openat(cur, "..", parentFlags, 0)
		if err != nil {
			return false, err
		}
		var pst unix.Stat_t
		if err := unix.Fstat(parent, &pst); err != nil || pst.Dev == st.Dev && pst.Ino == st.Ino {
			unix.Close(parent)
			return false, err
		}
		if owned >= 0 {
			unix.Close(owned)
		}
		owned, cur, st = parent, parent, pst
		var m unix.Stat_t
		switch err := unix.Fstatat(cur, marker.Name, &m, unix.AT_SYMLINK_NOFOLLOW); {
		case err == nil && m.Mode&unix.S_IFMT != unix.S_IFDIR:
			return true, nil
		case err != nil && !errors.Is(err, unix.ENOENT):
			return false, err
		}
	}
}
