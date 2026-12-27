// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"maps"
	"slices"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/operator"
)

// logDropped is how many entries of each request log the node's controllers gave way, across its lives.
func (n *Node) logDropped() (redfish, ipmi int) {
	n.mu.Lock()
	l, dropped, ipmiDropped := n.life, n.dropped, n.ipmiDropped
	n.mu.Unlock()
	for _, c := range l.controllers() {
		dropped += c.Dropped()
		ipmiDropped += c.IPMI().Dropped()
	}
	return dropped, ipmiDropped
}

// Validity is the run-validity block as status serves it.
func (n *Node) Validity() operator.Validity {
	n.mu.Lock()
	v, mo, held := n.validity, n.model, n.held
	v.Failures = slices.Clone(n.failures)
	if len(n.dark) > 0 {
		v.Dark = slices.Sorted(maps.Keys(n.dark))
	}
	n.mu.Unlock()
	v.Unvalidated, v.Source = slices.Clone(v.Unvalidated), slices.Clone(v.Source)
	v.Pins, v.Placement = n.pins.List(), n.Placement()
	v.Dropped, v.IPMIDropped = n.logDropped()
	v.SOLLost = n.solLost.Load()
	v.ScheduleFailed = n.sched.failures()
	if c := n.refusedExpands.Load(); c > 0 {
		v.Divergences = []operator.Divergence{{Kind: operator.ExpandBounds, Count: int(c)}}
	}
	if mo != nil {
		mo.made.Now(&v, n.clk.Now(), held)
		if h, ok := n.host.(vm.Host); ok { // a program is given no boot and no device that it could lack
			for _, what := range h.Unmet() {
				v.Divergences = append(v.Divergences,
					operator.Divergence{Kind: operator.HostBoot, Where: mo.computer, What: what})
			}
		}
		if n.setup != nil {
			v.Divergences = append(v.Divergences,
				operator.Divergence{Kind: hostSetup, Where: mo.computer, What: n.setup.Word()})
		}
		if set := mo.ipmi(); set != nil {
			ctl := n.current()
			channel, _ := ctl.IPMITable(context.Background(), nil).Channel()
			blueprint.LimitInForce(v.Source, set.Channel, channel.Limit)
			mo.solNow(v.Source, ctl)
			for _, r := range ctl.IPMIRefusals() {
				v.Divergences = append(v.Divergences,
					operator.Divergence{Kind: operator.NoIPMILogin, Where: r.Where, What: r.Why})
			}
			if set.Identify == nil {
				v.Divergences = append(v.Divergences, operator.Divergence{Kind: operator.IPMIOnly, What: "the identify state"})
			}
		}
		v.Unmodelled, v.Unlisted = n.unmodelled()
	}
	return operator.Present(v)
}

// Placement is what the node shows at each place its platform declares; none where the BMC's own firmware answers, which knows
// of none.
func (n *Node) Placement() []operator.Placed {
	if n.cfg.Emulate != nil {
		return nil
	}
	n.mu.Lock()
	tree, places := n.tree, n.places
	n.mu.Unlock()
	var out []operator.Placed
	for _, s := range places.Shown(tree) {
		p := operator.Placed{Name: s.Name, Value: s.Value, From: "capture"}
		if s.Given {
			p.From = "start"
		}
		out = append(out, p)
	}
	return out
}

// requests are the requests of every surface, in the order they came.
func (n *Node) requests() []controller.LogEntry { return n.current().Requests() }

func (n *Node) redfishLog() []controller.LogEntry { return n.current().Log() }

func (n *Node) ipmiLog() []controller.IPMILogEntry { return n.current().IPMI().Log() }

// readable is a log that is read with no error.
func readable[R any](log func() []R) func() ([]R, error) {
	return func() ([]R, error) { return log(), nil }
}

// maxUnmodelled is the most unmodelled writes a node lists, as each of its controllers does.
const maxUnmodelled = 1024

// unmodelled are the node's unmodelled writes across its lives, and how many found no room in the list.
func (n *Node) unmodelled() ([]controller.UnmodelledWrite, int) {
	n.mu.Lock()
	l, rows, over := n.life, slices.Clone(n.carried), n.unlisted
	n.mu.Unlock()
	cs := l.controllers()
	for _, id := range slices.Sorted(maps.Keys(cs)) {
		rows, over = folded(rows, over, cs[id].Unmodelled(), cs[id].Unlisted())
	}
	return rows, over
}

// carry keeps the unmodelled writes, and the count of request-log entries given way, of a controller the node replaces
// within its life.
func (n *Node) carry(us []controller.UnmodelledWrite, unlisted, dropped int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.carried, n.unlisted = folded(n.carried, n.unlisted, us, unlisted)
	n.dropped += dropped
}

// folded is rows and over with us and unlisted added: a write already listed counted again, a new one listed while
// there is room, and counted over the list's bound when there is none.
func folded(rows []controller.UnmodelledWrite, over int, us []controller.UnmodelledWrite,
	unlisted int) ([]controller.UnmodelledWrite, int) {
	over += unlisted
	for _, u := range us {
		i := slices.IndexFunc(rows, func(r controller.UnmodelledWrite) bool {
			return r.Method == u.Method && r.Path == u.Path && r.Property == u.Property
		})
		switch {
		case i >= 0:
			rows[i].Count += u.Count
		case len(rows) < maxUnmodelled:
			rows = append(rows, u)
		default:
			over += u.Count
		}
	}
	return rows, over
}
