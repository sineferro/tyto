// SPDX-License-Identifier: BSD-3-Clause

package trace

import (
	"errors"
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

func TestRemove(t *testing.T) {
	w, dir := writerUnder(t)
	defer w.Close()
	if _, err := w.Put("bodies/1.resp", []byte("x")); err != nil {
		t.Fatal(err)
	}
	t.Run("a sidecar is removed", func(t *testing.T) {
		if err := w.Remove("bodies/1.resp"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(dir, "bodies/1.resp")); !os.IsNotExist(err) {
			t.Errorf("the sidecar is still there: %v", err)
		}
	})
	t.Run("a name that is not a sidecar's is refused, and the file kept", func(t *testing.T) {
		for _, name := range []string{File, "../out/" + File, "bodies"} {
			if err := w.Remove(name); !errors.Is(err, ErrMalformed) {
				t.Errorf("Remove(%q): %v, want ErrMalformed", name, err)
			}
		}
		if _, err := os.Lstat(filepath.Join(dir, File)); err != nil {
			t.Errorf("the trace: %v", err)
		}
	})
}
