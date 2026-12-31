// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/nodeapi"
)

// FeedSupplies has, by each feed of the platform levels of SupplyRoost, the machine key of the supply that it alone feeds.
var FeedSupplies = map[string]string{"feed-a": "psu1.power", "feed-b": "psu2.power"}

// SupplyRoost is a copy of tyto's test roost in which platform levels has two supplies, either of which keeps it running.
func SupplyRoost(t *testing.T, tyto, roost string) string {
	t.Helper()
	return changed(t, tyto, roost, "levels",
		"\ncomponents:\n", `
components:
  psu1: {kind: psu}
  psu2: {kind: psu}
`,
		"\n  sources: {feed-a: {external: true}}\n  graph: {feed-a: []}\n", `
  sources: {feed-a: {external: true}, feed-b: {external: true}}
  graph: {feed-a: [psu1], feed-b: [psu2]}
`,
		"\nstatechart:\n", `
statechart:
  psu1: {regions: [power], parentEvents: {ac-loss: propagate, ac-restore: power-on}}
  psu2: {regions: [power], parentEvents: {ac-loss: propagate, ac-restore: power-on}}
`)
}

// TakesFeeds runs what a node of two feeds does as each goes and comes back, on a rig that has both. supplies is as FeedSupplies.
func TakesFeeds(t *testing.T, start Rig, supplies map[string]string) {
	r := &rig{t, start}
	var other string
	for feed := range supplies {
		if feed != r.Feed {
			other = feed
		}
	}
	holds := func(after, node, host, own, others string) {
		t.Helper()
		t.Log("after " + after)
		r.holds(map[string]string{nodePower: node, hostPower: host, supplies[r.Feed]: own, supplies[other]: others})
	}
	silent := func(what string, a nodeapi.Act) {
		t.Helper()
		seq := need(r, r.Node.Machine).Seq
		r.do(a)
		if got, _ := r.changed(seq, nodePower, hostPower, supplies[r.Feed], supplies[other]); len(got) != 0 {
			r.Errorf("%s changed the power to %q", what, got)
		}
	}
	holds("the start", "main", "on", "on", "on")
	silent("the return of a feed that is there", restore(other))
	r.do(loss(other))
	holds("the loss of one", "main", "on", "on", "off")
	silent("its loss again", loss(other))
	saved := need(r, r.Node.Snapshot)
	r.do(loss(r.Feed))
	holds("the loss of both", "ac-off", "off", "off", "off")
	silent("the loss of one of both", loss(other))
	r.do(restore(other))
	holds("the return of the first that went", "standby", "off", "off", "on")
	r.do(restore(r.Feed))
	holds("the return of both", "standby", "off", "on", "on")
	r.do(loss(r.Feed))
	holds("the loss of the other", "standby", "off", "off", "on")
	if err := r.Node.Restore(r.Context(), saved); err != nil {
		r.Fatal(err)
	}
	holds("a restore from the loss of one", "main", "on", "on", "off")
	r.do(loss(r.Feed), restore(r.Feed))
	holds("a loss and a return since", "standby", "off", "on", "off")

	// Of two acts of one instant the first is done first, so a return before a loss keeps the AC.
	r.do(scale(0))
	at := need(r, r.Node.Clock).Now.Add(time.Second)
	seq := need(r, r.Node.Machine).Seq
	r.schedule(at, restore(other))
	r.schedule(at, loss(r.Feed))
	r.do(nodeapi.Act{Name: "clock-advance", Body: map[string]string{"by": "2s"}})
	holds("both at one instant", "standby", "off", "off", "on")
	if got, _ := r.changed(seq, nodePower); slices.Contains(got, "ac-off") {
		r.Errorf("the AC was away between two acts of one instant: %q", got)
	}
}
