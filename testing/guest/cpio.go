// SPDX-License-Identifier: BSD-3-Clause

package guest

import (
	"fmt"
	"io"
	"slices"
)

// entry is one file or directory of an archive.
type entry struct {
	name string
	mode uint32 // type and permission bits
	data []byte
}

const (
	modeDir  = 0o040755
	modeFile = 0o100755
)

// writeCpio writes the entries as a newc archive, which is what a kernel unpacks as an initial root. Everything in it
// is owned by root and dated zero, so the same entries give the same bytes.
func writeCpio(w io.Writer, entries []entry) error {
	pad := func(n int) error {
		_, err := w.Write(make([]byte, -n&3))
		return err
	}
	for i, e := range append(slices.Clip(entries), entry{name: "TRAILER!!!"}) {
		// magic, inode, mode, uid, gid, links, mtime, size, device (2), rdevice (2), name size, checksum
		hdr := fmt.Sprintf("070701%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X",
			i+1, e.mode, 0, 0, 1, 0, len(e.data), 0, 0, 0, 0, len(e.name)+1, 0)
		if _, err := io.WriteString(w, hdr+e.name+"\x00"); err != nil {
			return err
		}
		if err := pad(len(hdr) + len(e.name) + 1); err != nil {
			return err
		}
		if _, err := w.Write(e.data); err != nil {
			return err
		}
		if err := pad(len(e.data)); err != nil {
			return err
		}
	}
	return nil
}
