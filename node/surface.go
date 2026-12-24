// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/answerer"
	surf "github.com/sineferro/tyto/view/life"
)

// redfishSurface is the word the platform and the operator use for the life of the BMC's Redfish service.
const redfishSurface = "redfish"

// surfaceOf is the life of the BMC's Redfish service that its set at the node's level states, up, climbing ld where it is
// not nil, or none where it states neither a life nor a ladder, or the node replays. A service with a ladder and no life
// restarts as long as the controller boots.
func surfaceOf(mo *model, clk clock.Clock, freeze func() any, ld *surf.Ladder) *surf.Surface {
	if mo == nil {
		return nil
	}
	set := mo.pl.Sets[string(answerer.BMC)]
	if set == nil {
		return nil
	}
	if sl := set.Capabilities.SurfaceLife; sl != nil && sl.Redfish != nil {
		return surf.New(clk, *sl.Redfish, freeze, ld)
	}
	if ld == nil {
		return nil
	}
	return surf.New(clk, platform.Surface{Restart: mo.bootTime(answerer.BMC)}, freeze, ld)
}

// ladder is the load ladder the set of controller id states at the model's level, nil for none or a node that replays.
func (mo *model) ladder(id answerer.ID) *platform.Ladder {
	if mo == nil || mo.pl.Sets[string(id)] == nil {
		return nil
	}
	return mo.pl.Sets[string(id)].Capabilities.Ladder
}

// ladder is what controller id of l climbs by of, drawing from the seed of l, which is its own for each life, and
// recovering through l's recoveries; nil where of is.
func (l *life) ladder(of *platform.Ladder, seed []byte, id answerer.ID) *surf.Ladder {
	if of == nil {
		return nil
	}
	return &surf.Ladder{Of: of, Seed: seedOf(seed, "load", string(id)), Recover: func() {
		l.pmu.Lock()
		l.pending[id] = true
		l.pmu.Unlock()
		select {
		case l.recovering <- struct{}{}:
		default: // the recoveries will find id among the pending
		}
	}}
}

// recoveries restarts each controller of l whose load drew a recovery, until ctx ends. A panic restarting one is l's
// crash, which ends them.
func (n *Node) recoveries(ctx context.Context, l *life) {
	defer caught(func() { n.crash(l, "recovery") })
	for {
		select {
		case <-l.recovering:
			l.pmu.Lock()
			ids := slices.Sorted(maps.Keys(l.pending))
			clear(l.pending)
			l.pmu.Unlock()
			for _, id := range ids {
				n.recover(l, id)
				crashPoint(n.index, "recovery over")
			}
		case <-ctx.Done():
			return
		}
	}
}

// recover restarts controller id of l, which recovered from its load by itself, unless the node serves another life,
// the controller is down after a panic, or a reboot has ended the restart its draw began. It holds the operator's lock
// and settles nothing: the life waits for it to end, and a move it makes needs the life to end, so the watch takes
// what its reboot makes active.
func (n *Node) recover(l *life, id answerer.ID) {
	crashPoint(n.index, "recovering")
	n.opmu.Lock()
	defer n.opmu.Unlock()
	n.mu.Lock()
	current := n.life == l
	n.mu.Unlock()
	if !current {
		return
	}
	sf := l.surface
	if r, ok := l.relays[id]; ok {
		if _, down := r.current(); down {
			return
		}
		sf = r.load
	}
	if st := sf.Status(); st.State != surf.Restarting || st.Cause.By != surf.ByLoad {
		return
	}
	l.controllers()[string(id)].Recover()
	crashPoint(n.index, "recovered")
}

// stopSurfaces stops the timers of every surface of l, which no listener follows once l has ended.
func (l *life) stopSurfaces() {
	for _, s := range l.loaded() {
		s.Stop()
	}
}

// loaded are the surfaces that l serves and the load of each controller it relays to.
func (l *life) loaded() []*surf.Surface {
	out := l.surfaces()
	for _, r := range l.relays {
		if r.load != nil {
			out = append(out, r.load)
		}
	}
	return out
}

// surfaces are the surfaces that l serves.
func (l *life) surfaces() (out []*surf.Surface) {
	if l.surface != nil {
		out = append(out, l.surface)
	}
	if l.ipmi != nil {
		out = append(out, l.ipmi.surface)
	}
	return out
}

// surfaceNow is the life of the Redfish service the node serves now, nil where its level states none.
func (n *Node) surfaceNow() *surf.Surface {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.life.surface
}

// sockets are the gates of the node's surfaces, none while it does not serve.
func (n *Node) sockets() []*gate {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.gates
}

// poke has each socket look at the surface of the life the node serves now.
func (n *Node) poke() {
	for _, g := range n.sockets() {
		g.poke()
	}
}

// suitNow waits for each socket to suit the state of the surface the node serves now, where it has one.
func (n *Node) suitNow() {
	for _, g := range n.sockets() {
		if s := g.surface(); s != nil {
			g.settle(s)
		}
	}
}

// suit waits for the socket of s to suit its state.
func (n *Node) suit(s *surf.Surface) {
	for _, g := range n.sockets() {
		g.settle(s)
	}
}

// rebooted ends the states of the surfaces of l that the controller's reboot by the act by ends, and waits for their sockets
// to suit them.
func (n *Node) rebooted(l *life, by string) {
	for _, s := range l.surfaces() {
		s.Rebooted(by)
		n.suit(s)
	}
	if l.ipmi != nil {
		select {
		case l.ipmi.rebooted <- struct{}{}:
		default: // the listener has yet to take the last
		}
	}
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

var errSurface = operator.Invalid("no-surface", errors.New("node: no such surface"))

// Set puts the surface of controller in state, which ends after end where it is not zero. A controller the node does not
// know, or a surface that is none or that the node serves at no level, is a refusal; a controller that has no such surface
// at the node's level, a dark one included, or whose own image is dark, is a conflict.
func (s surfaces) Set(id, surface, state string, end time.Duration) error {
	n := s.n
	n.opmu.Lock()
	defer n.opmu.Unlock()
	n.mu.Lock()
	mo, l := n.model, n.life
	n.mu.Unlock()
	if _, known := mo.pl.Sets[id]; !known {
		return errController
	}
	if surface != redfishSurface && (surface != ipmiSurface || n.ipmi == nil) {
		return errSurface
	}
	sf := l.surface
	if surface == ipmiSurface {
		if l.ipmi == nil || !l.ipmi.stated {
			return operator.Conflict("surface-absent")
		}
		sf = l.ipmi.surface
	}
	switch {
	case id != string(answerer.BMC) || sf == nil:
		return operator.Conflict("surface-absent")
	case mo.dark(answerer.BMC):
		return operator.Conflict("controller-dark")
	}
	if err := sf.Set(surf.State(state), end); err != nil {
		return err
	}
	n.suit(sf)
	return nil
}

// List is the surfaces of each controller that has any, in the order of their ids: the BMC's Redfish service and its IPMI
// over LAN, and the Redfish service of each relayed controller with a load ladder, as the BMC relays it.
func (s surfaces) List() []operator.Surface {
	s.n.mu.Lock()
	l := s.n.life
	s.n.mu.Unlock()
	sfs := map[answerer.ID]*surf.Surface{}
	if l.surface != nil {
		sfs[answerer.BMC] = l.surface
	}
	for id, r := range l.relays {
		if r.load != nil {
			sfs[id] = r.load
		}
	}
	var rows []operator.Surface
	add := func(id answerer.ID, word string, s *surf.Surface) {
		st := s.Status()
		row := operator.Surface{Controller: string(id), Surface: word, State: string(st.State), Since: st.Since,
			By: st.Cause.By}
		if !st.Until.IsZero() {
			row.Until = &st.Until
		}
		if st.Cause.By == surf.ByTrigger {
			row.Trigger = &st.Cause.Trigger
		}
		rows = append(rows, row)
	}
	lan := l.ipmi != nil && l.ipmi.stated
	if lan && l.surface == nil {
		sfs[answerer.BMC] = nil
	}
	for _, id := range slices.Sorted(maps.Keys(sfs)) {
		if s := sfs[id]; s != nil {
			add(id, redfishSurface, s)
		}
		if lan && id == answerer.BMC {
			add(id, ipmiSurface, l.ipmi.surface)
		}
	}
	return rows
}
