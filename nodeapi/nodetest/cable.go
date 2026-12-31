// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"context"
	"slices"
	"testing"

	"github.com/sineferro/tyto/nodeapi"
)

// The platform of tyto's test roost whose host has a network card, and the port of that.
const (
	CablePlatform = "media"
	CablePort     = "Eth0"
)

// TakesCable runs how a node has the cable of a card of its computer pulled, on a rig that has all of them in.
func TakesCable(t *testing.T, start Rig, port string) {
	r, key := &rig{t, start}, "host.cable."+port
	pull := func(port string, out bool) nodeapi.Act {
		return nodeapi.Act{Name: "machine-cable", Body: map[string]any{"computer": "host", "port": port, "out": out}}
	}
	out := func(what string, want bool) {
		t.Helper()
		if v, there := need(r, r.Node.Machine).State[key]; there != want || v != (nodeapi.Value{}) {
			r.Errorf("%s its key is there: %v, with %+v", what, there, v)
		}
	}
	out("at the start", false)
	seq, saved := need(r, r.Node.Machine).Seq, need(r, r.Node.Snapshot)
	r.do(pull(port, true), pull(port, true))
	out("with the cable out", true)
	r.do(loss(r.Feed), restore(r.Feed))
	out("after a loss of AC", true)
	r.do(pull(port, false), pull(port, false))
	out("with it back", false)
	c := need(r, func(ctx context.Context) (nodeapi.Changes, error) { return r.Node.Changes(ctx, seq) })
	var gone []bool
	for _, one := range c.Changes {
		if one.Key == key {
			gone = append(gone, one.Gone)
		}
	}
	if !slices.Equal(gone, []bool{false, true}) {
		r.Errorf("its changes have the key gone as %v, want it there and then gone", gone)
	}
	// The other end of the link may be down too, and neither undoes the other.
	down, up := "host.link-down."+port, func(up bool) nodeapi.Act {
		return links{{"computer": "host", "port": port, "up": up}}.act()
	}
	r.do(up(false), pull(port, true), pull(port, false))
	if _, there := need(r, r.Node.Machine).State[down]; !there {
		r.Errorf("its link is up once the cable is back, and its other end is not")
	}
	r.do(up(true))
	if _, there := need(r, r.Node.Machine).State[down]; there {
		r.Errorf("its link is down with its other end up")
	}
	r.refused("a port that is none", r.Node.Do(r.Context(), pull("no-such-port", true)), 400, "invalid")
	r.do(pull(port, true))
	if err := r.Node.Restore(r.Context(), saved); err != nil {
		r.Fatal(err)
	}
	out("after a restore from before it", false)
}
