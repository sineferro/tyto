// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sineferro/tyto/testing/testkit"
)

// born is when the file at p was made, in nanoseconds.
func born(t *testing.T, p string) int64 {
	t.Helper()
	var st unix.Statx_t
	testkit.Must(t, unix.Statx(unix.AT_FDCWD, p, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &st))
	if st.Mask&unix.STATX_BTIME == 0 {
		t.Skip("the filesystem keeps no birth time")
	}
	return st.Btime.Sec*1e9 + int64(st.Btime.Nsec)
}
