// SPDX-License-Identifier: BSD-3-Clause

package trace

import (
	"maps"
	"slices"
	"sort"
)

// seqs is a set of sequence numbers kept as runs, so numbers that come nearly in order cost a run, not one entry
// each. A number that does not extend the last run waits in fresh, and all that wait are merged into the runs at
// once when they pass an eighth of them, so no order of numbers costs more per number than a sort does, and those
// waiting hold little beside the runs.
type seqs struct {
	runs  [][2]int // sorted, apart, each the first and last of a run
	fresh map[int]struct{}
}

func (s *seqs) has(n int) bool {
	if _, ok := s.fresh[n]; ok {
		return true
	}
	i := sort.Search(len(s.runs), func(i int) bool { return s.runs[i][1] >= n })
	return i < len(s.runs) && s.runs[i][0] <= n
}

// add puts n in the set, and says whether it was not there already.
func (s *seqs) add(n int) bool {
	if s.has(n) {
		return false
	}
	k := len(s.runs)
	switch {
	case k > 0 && n == s.runs[k-1][1]+1:
		s.runs[k-1][1] = n
	case k == 0 || n > s.runs[k-1][1]:
		s.runs = append(s.runs, [2]int{n, n})
	default:
		if s.fresh == nil {
			s.fresh = map[int]struct{}{}
		}
		s.fresh[n] = struct{}{}
		if len(s.fresh) > max(len(s.runs)/8, 64) {
			s.merge()
		}
	}
	return true
}

// merge puts the numbers waiting into the runs.
func (s *seqs) merge() {
	fresh := slices.Sorted(maps.Keys(s.fresh))
	out := make([][2]int, 0, len(s.runs)+len(fresh))
	put := func(r [2]int) {
		if k := len(out); k > 0 && r[0] <= out[k-1][1]+1 {
			out[k-1][1] = max(out[k-1][1], r[1])
			return
		}
		out = append(out, r)
	}
	i, j := 0, 0
	for i < len(s.runs) || j < len(fresh) {
		if j == len(fresh) || i < len(s.runs) && s.runs[i][0] < fresh[j] {
			put(s.runs[i])
			i++
		} else {
			put([2]int{fresh[j], fresh[j]})
			j++
		}
	}
	s.runs, s.fresh = slices.Clip(out), nil
}
