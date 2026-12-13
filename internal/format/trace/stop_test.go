// SPDX-License-Identifier: BSD-3-Clause

package trace_test

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
)

// stopped writes lines 1..n and then stop, and returns the trace's path.
func stopped(t *testing.T, n int, stop trace.Stop) string {
	t.Helper()
	dir := newDir(t)
	w := create(t, dir)
	for seq := 1; seq <= n; seq++ {
		addAll(t, w, line(seq))
	}
	if err := w.Stop(stop); err != nil {
		t.Fatalf("Stop(%+v): %v", stop, err)
	}
	if err := w.Add(line(n + 1)); err == nil {
		t.Error("a line after the stop was taken")
	}
	if err := w.Stop(stop); err == nil {
		t.Error("a second stop was taken")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, trace.File)
}

func TestStop(t *testing.T) {
	t.Run("the stop is the last line and reads back with what it cut", func(t *testing.T) {
		for _, stop := range []trace.Stop{{T: 12.5, Cut: []int{}}, {T: 300.25, Cut: []int{3, 1}}} {
			tr := read(t, stopped(t, 3, stop))
			if tr.Stop == nil || !reflect.DeepEqual(*tr.Stop, stop) || len(tr.Lines) != 3 {
				t.Errorf("read stop %+v and %d lines, want %+v and 3", tr.Stop, len(tr.Lines), stop)
			}
		}
	})
	t.Run("a stop that cuts a seq it cannot name is refused", func(t *testing.T) {
		for _, cut := range [][]int{{0}, {2, 2}} {
			dir := newDir(t)
			w := create(t, dir)
			if err := w.Stop(trace.Stop{T: 1, Cut: cut}); !errors.Is(err, trace.ErrMalformed) {
				t.Errorf("Stop cutting %v: %v, want ErrMalformed", cut, err)
			}
			if err := w.Stop(trace.Stop{T: 1, Cut: []int{}}); err != nil {
				t.Errorf("a valid stop after the refused one: %v", err)
			}
		}
	})
}
