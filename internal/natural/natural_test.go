// SPDX-License-Identifier: BSD-3-Clause

package natural

import (
	"slices"
	"testing"
)

func TestCompare(t *testing.T) {
	want := []string{"", "01", "1", "2", "10", "99999999999999999999", "100000000000000000000", "P", "P1", "P2", "P10", "Q1"}
	got := slices.Clone(want)
	slices.Reverse(got)
	if slices.SortFunc(got, Compare); !slices.Equal(got, want) {
		t.Errorf("sorted as %q, want %q", got, want)
	}
}
