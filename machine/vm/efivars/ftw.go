// SPDX-License-Identifier: BSD-3-Clause

package efivars

import "bytes"

var ftwID = []byte{0x2b, 0x29, 0x58, 0x9e, 0x68, 0x7c, 0x7d, 0x49, 0xa0, 0xce, 0x65, 0x00, 0xfd, 0x9f, 0x1b, 0x95}

// pending says whether the firmware's work area, which starts at a block boundary behind the store, holds a write that is
// not done. A queue that makes no sense counts as one: the firmware would find its own way, and a change of ours may not.
func pending(img []byte, from, block int) bool {
	for at := (from + block - 1) / block * block; at+32 <= len(img); at += block {
		if bytes.Equal(img[at:at+16], ftwID) {
			return queuePending(img[at+32:], le.Uint64(img[at+24:]))
		}
	}
	return false
}

func queuePending(q []byte, size uint64) bool {
	if size > uint64(len(q)) {
		return true
	}
	q = q[:size]
	pend := false
	for len(q) >= 40 && q[0] != 0xff {
		st, n, private := q[0], le.Uint64(q[24:]), le.Uint64(q[32:])
		if st&1 != 0 || private > uint64(len(q)) || n > uint64(len(q)) {
			return true
		}
		pend = st&2 == 0 && st&4 != 0
		rec := 40 + private
		if n != 0 && rec > (uint64(len(q))-40)/n {
			return true
		}
		q = q[40+n*rec:]
	}
	return pend
}
