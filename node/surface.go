// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
	surf "github.com/sineferro/tyto/view/life"
)

// redfishSurface is the word the platform and the operator use for the life of the BMC's Redfish service.
const redfishSurface = "redfish"

// surfaceOf is the life of the BMC's Redfish service that its set at the node's level states, up, or none where it states
// none or the node replays.
func surfaceOf(mo *model, clk clock.Clock, freeze func() any) *surf.Surface {
	if mo == nil {
		return nil
	}
	set := mo.pl.Sets[string(answerer.BMC)]
	if set == nil || set.Capabilities.SurfaceLife == nil || set.Capabilities.SurfaceLife.Redfish == nil {
		return nil
	}
	return surf.New(clk, *set.Capabilities.SurfaceLife.Redfish, freeze)
}

// surfaceNow is the life of the Redfish service the node serves now, nil where its level states none.
func (n *Node) surfaceNow() *surf.Surface {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.life.surface
}

// poke has the Redfish socket look at the surface of the life the node serves now.
func (n *Node) poke() {
	n.mu.Lock()
	g := n.gate
	n.mu.Unlock()
	if g != nil {
		g.poke()
	}
}

// suitNow waits for the Redfish socket to suit the state of the surface the node serves now, where it has one.
func (n *Node) suitNow() {
	if s := n.surfaceNow(); s != nil {
		n.suit(s)
	}
}

// suit waits for the Redfish socket to suit the state of s.
func (n *Node) suit(s *surf.Surface) {
	n.mu.Lock()
	g := n.gate
	n.mu.Unlock()
	if g != nil {
		g.settle(s)
	}
}

// endSurface ends the state of the Redfish service of the life the node serves, as a reset of the controller does.
func (n *Node) endSurface() {
	if s := n.surfaceNow(); s != nil {
		n.ended(s)
	}
}

// ended ends the state of s, and waits for the socket to suit it.
func (n *Node) ended(s *surf.Surface) {
	s.Reset()
	n.suit(s)
}

// surfaceRows has the reports, in out, list what the Redfish surface shows apart from the truth while it is stale: for the
// BMC and each controller it relays, what that controller shows from the copy. A controller whose surface has a life has a
// report whether or not it desyncs, so that its stale rows have a place; while the surface is not stale its rows are the
// controller's beliefs alone.
func (n *Node) surfaceRows(mo *model, truth machine.Instant, out map[string]belief.Report) {
	n.mu.Lock()
	l := n.life
	n.mu.Unlock()
	if l.surface == nil {
		return
	}
	cp, stale := l.surface.Copy()
	f, _ := cp.(*controller.Frozen)
	if !stale || f == nil {
		if _, desyncs := mo.beliefs[answerer.BMC]; !desyncs {
			out[string(answerer.BMC)] = belief.StaleReport(string(answerer.BMC), truth, truth, nil, time.Time{})
		}
		return
	}
	shown := map[answerer.ID]machine.Instant{answerer.BMC: f.Own}
	for id, r := range l.relays {
		shown[id] = r.frozenView(f, f.Own)
	}
	for id, view := range shown {
		if b, desyncs := mo.beliefs[id]; desyncs {
			out[string(id)] = b.Stale(view, mo.shownKeys(id), f.At)
		} else {
			out[string(id)] = belief.StaleReport(string(id), view, truth, mo.shownKeys(id), f.At)
		}
	}
}

// surfaces are the node's surfaces as the operator sets and reads them.
type surfaces struct{ n *Node }

var errSurface = errors.New("node: no such surface")

// Set puts the surface of controller in state, which ends after end where it is not zero. A controller the node does not
// know, or a surface word that is none, is a refusal; a controller that has no such surface at the node's level, a dark
// one included, or whose own image is dark, is a conflict.
func (s surfaces) Set(id, surface, state string, end time.Duration) error {
	n := s.n
	n.opmu.Lock()
	defer n.opmu.Unlock()
	n.mu.Lock()
	mo, l := n.model, n.life
	n.mu.Unlock()
	if _, known := mo.pl.Sets[id]; !known || surface != redfishSurface {
		return errSurface
	}
	if id != string(answerer.BMC) || l.surface == nil || mo.dark(answerer.BMC) {
		return operator.ErrConflict
	}
	if err := l.surface.Set(surf.State(state), end); err != nil {
		return errors.Join(errSurface, err)
	}
	n.suit(l.surface)
	return nil
}

// List is the surface of each controller that has one, in the order of their ids.
func (s surfaces) List() []operator.Surface {
	sf := s.n.surfaceNow()
	if sf == nil {
		return nil
	}
	st := sf.Status()
	row := operator.Surface{Controller: string(answerer.BMC), Surface: redfishSurface, State: string(st.State), Since: st.Since}
	if !st.Until.IsZero() {
		row.Until = &st.Until
	}
	row.By = st.Cause.By
	if st.Cause.By == surf.ByTrigger {
		row.Trigger = &st.Cause.Trigger
	}
	return []operator.Surface{row}
}
