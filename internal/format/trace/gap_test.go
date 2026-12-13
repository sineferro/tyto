// SPDX-License-Identifier: BSD-3-Clause

package trace_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
)

func TestGap(t *testing.T) {
	t.Run("gaps read back in the order written, between the lines around them", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		gaps := []trace.Gap{{Lost: 3, From: 1.5, To: 4.25}, {Lost: 1, From: 9, To: 9}}
		addAll(t, w, line(1))
		for _, g := range gaps {
			if err := w.Gap(g); err != nil {
				t.Fatalf("Gap(%+v): %v", g, err)
			}
		}
		addAll(t, w, line(6))
		tr := closeAndRead(t, w, dir)
		if !reflect.DeepEqual(tr.Gaps, gaps) || len(tr.Lines) != 2 {
			t.Errorf("read gaps %+v and %d lines, want %+v and 2", tr.Gaps, len(tr.Lines), gaps)
		}
	})
	t.Run("a gap that loses nothing, or ends before it starts, is refused", func(t *testing.T) {
		for _, g := range []trace.Gap{{Lost: 0, From: 1, To: 1}, {Lost: 2, From: 5, To: 4}} {
			dir := newDir(t)
			w := create(t, dir)
			if err := w.Gap(g); !errors.Is(err, trace.ErrMalformed) {
				t.Errorf("Gap(%+v): %v, want ErrMalformed", g, err)
			}
			if err := w.Gap(trace.Gap{Lost: 1, From: 1, To: 1}); err != nil {
				t.Errorf("a valid gap after the refused one: %v", err)
			}
		}
	})
}
