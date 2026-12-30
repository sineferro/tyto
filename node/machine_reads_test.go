// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
)

func TestAPageOfChangesEndsWithAnInstant(t *testing.T) {
	const most = operator.MaxChanges
	type batch struct{ second, changes, marks int } // the marks come last
	type page struct {
		changes     int
		seq         uint64
		more, whole bool
	}
	for name, tc := range map[string]struct {
		batches []batch
		after   uint64
		want    page
	}{
		"nothing new":                              {nil, 7, page{0, 7, false, true}},
		"an instant that just fits":                {[]batch{{1, 1, 0}, {2, most - 1, 0}}, 0, page{most, most, false, true}},
		"an instant that does not fit any more":    {[]batch{{1, 2, 0}, {2, most - 1, 0}}, 0, page{2, 2, true, true}},
		"an instant of two batches":                {[]batch{{1, 2, 0}, {2, 1, 0}, {2, most - 2, 0}}, 0, page{2, 2, true, true}},
		"from inside a batch":                      {[]batch{{1, 5, 0}, {2, 1, 0}}, 3, page{3, 6, false, true}},
		"the rest of an instant of too many":       {[]batch{{1, most + 2, 0}}, 2, page{most, most + 2, false, true}},
		"an instant of too many":                   {[]batch{{1, most + 1, 0}, {2, 1, 0}}, 0, page{0, 0, true, false}},
		"an instant of too many behind another":    {[]batch{{1, 2, 0}, {2, most + 1, 0}}, 1, page{1, 2, true, true}},
		"marks take no room":                       {[]batch{{1, most, 3}, {2, 0, 1}}, 0, page{most, most + 4, false, true}},
		"marks before an instant that is too much": {[]batch{{1, 0, 2}, {2, most + 1, 0}}, 0, page{0, 2, true, true}},
	} {
		t.Run(name, func(t *testing.T) {
			var batches []machine.Batch
			var seq uint64
			for _, b := range tc.batches {
				made := machine.Batch{At: epoch.Add(time.Duration(b.second) * time.Second)}
				for i := range b.changes + b.marks {
					key := statekey.Key("host.power")
					if i >= b.changes {
						key = statekey.Region("card", statekey.Renewed)
					}
					seq++
					made.Events = append(made.Events, machine.Event{Seq: seq, Change: machine.Change{Key: key}})
				}
				batches = append(batches, made)
			}
			got := pageOf(batches, tc.after)
			if is := (page{len(got.Changes), got.Seq, got.More, got.Whole}); is != tc.want {
				t.Fatalf("the page is %+v, want %+v", is, tc.want)
			}
			for i, c := range got.Changes {
				if c.Seq != tc.after+1+uint64(i) {
					t.Fatalf("change %d of the page is number %d, want %d", i, c.Seq, tc.after+1+uint64(i))
				}
			}
		})
	}
}
