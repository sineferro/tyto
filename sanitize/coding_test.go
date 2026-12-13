// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"bytes"
	"compress/gzip"
	"testing"
)

// A coded body is decoded up to 64 MiB and no further: one decoding to exactly that is read whole, one byte more is
// left as it came.
func TestDecodeCap(t *testing.T) {
	const most = 64 << 20
	for n, opaque := range map[int]bool{most: false, most + 1: true} {
		var gz bytes.Buffer
		w, err := gzip.NewWriterLevel(&gz, gzip.BestSpeed)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(bytes.Repeat([]byte("a"), n)); err != nil || w.Close() != nil {
			t.Fatal(err)
		}
		o := newBudget().first(1, [][2]string{{"Content-Encoding", "gzip"}}, gz.Bytes())
		if o.opaque != opaque || !opaque && len(o.plain) != n {
			t.Errorf("a body decoding to %d bytes: opaque %t with %d bytes, want opaque %t", n, o.opaque, len(o.plain), opaque)
		}
	}
}
