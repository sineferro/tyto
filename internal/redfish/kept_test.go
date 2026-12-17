// SPDX-License-Identifier: BSD-3-Clause

package redfish

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestCompareHolds(t *testing.T) {
	t.Run("at most one change over the cap held", func(t *testing.T) {
		const n, most = 131000, 10
		array := func(v string) []byte { return []byte("[" + strings.TrimSuffix(strings.Repeat(v+",", n), ",") + "]") }
		a, errA := Walk(array("1"), math.MaxInt, math.MaxInt64)
		b, errB := Walk(array("2"), math.MaxInt, math.MaxInt64)
		if errA != nil || errB != nil {
			t.Fatalf("the bodies do not walk: %v, %v", errA, errB)
		}
		// The first ten by pointer as bytes: /0, /1, /10, /100, ...
		var want []Change
		for i := range n {
			want = append(want, Change{"/" + strconv.Itoa(i), "value", "1", "2"})
		}
		slices.SortFunc(want, byPointer)
		want = want[:most]
		got, capped := Compare(a, b, most)
		if !slices.Equal(got, want) || !capped {
			t.Errorf("Compare under %d = %v, capped %v; want %v, capped", most, got, capped, want)
		}
		k := kept{most: most}
		peak, found := 0, 0
		diff(a.root, b.root, nil, func(c Change) {
			k.add(c)
			found++
			peak = max(peak, len(k.held))
		})
		if peak > most+1 || found != n {
			t.Errorf("the comparison held up to %d changes of the %d found, want at most %d", peak, found, most+1)
		}
		under, capped := Compare(a, a, most)
		if len(under) != 0 || capped {
			t.Errorf("a body against itself = %v, capped %v; want no change, not capped", under, capped)
		}
	})
}
