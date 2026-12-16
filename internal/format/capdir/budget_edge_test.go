// SPDX-License-Identifier: BSD-3-Clause

package capdir_test

import (
	"errors"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
)

// A directory with no bodies ends its reading on a file the budget bounds by its size alone, with nothing after it for a
// later check to refuse.
func TestBudgetEdgeOfTheLastFile(t *testing.T) {
	dir, w := started(t)
	for _, l := range sampleLinks {
		if err := w.AddLink(l); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(endCapture()); err != nil {
		t.Fatal(err)
	}
	total := filesTotal(t, dir)
	t.Run("a budget of the files' total reads them all", func(t *testing.T) {
		if err := readAll(t, dir, total); err != nil {
			t.Errorf("at %d bytes: %v", total, err)
		}
	})
	t.Run("a budget one byte short refuses with ErrLimit", func(t *testing.T) {
		if err := readAll(t, dir, total-1); !errors.Is(err, capdir.ErrLimit) {
			t.Errorf("at %d bytes: %v, want ErrLimit", total-1, err)
		}
	})
}
