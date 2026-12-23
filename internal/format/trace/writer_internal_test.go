// SPDX-License-Identifier: BSD-3-Clause

package trace

import (
	"os"
	"path/filepath"
	"testing"
)

// The other half, a failed write cut back that leaves the writer taking lines, is TestAdd's.
func TestBrokenWriter(t *testing.T) {
	t.Run("a failed write that cannot be cut back takes the writer out of use", func(t *testing.T) {
		w, dir := writerUnder(t)
		defer w.Close()
		if err := w.Add(bare(1)); err != nil {
			t.Fatal(err)
		}
		// A handle that can neither write nor truncate: the write fails, and so does cutting it back.
		ro, err := os.Open(filepath.Join(dir, File))
		if err != nil {
			t.Fatal(err)
		}
		defer ro.Close()
		good := w.f
		w.f = ro
		if err := w.Add(bare(2)); err == nil {
			t.Fatal("a failed write was taken")
		}
		w.f = good
		if err := w.Add(bare(3)); err == nil {
			t.Error("a line was taken after a write that may have left part of a line")
		}
	})
}
