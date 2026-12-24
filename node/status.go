// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"maps"
	"slices"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/operator"
)

// logDropped is how many entries of each request log the node's controllers gave way, across its lives.
func (n *Node) logDropped() (redfish, ipmi int) {
	n.mu.Lock()
	l, dropped, ipmiDropped := n.life, n.dropped, n.ipmiDropped
	n.mu.Unlock()
	for _, c := range l.controllers() {
		dropped += c.Dropped()
		ipmiDropped += c.IPMIDropped()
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
	v.Pins = n.pins.List()
	v.Dropped, v.IPMIDropped = n.logDropped()
	v.SOLLost = n.solLost.Load()
	v.ScheduleFailed = n.sched.failures()
	if c := n.refusedExpands.Load(); c > 0 {
		v.Divergences = []operator.Divergence{{Kind: operator.ExpandBounds, Count: int(c)}}
	}
	if mo != nil {
		if u := mo.unvalidated(held); u != nil {
			v.Unvalidated = append(v.Unvalidated, *u)
		}
		v.Fixtures = mo.fixtures(n.clk.Now())
		v.Divergences = append(v.Divergences, mo.divergences()...)
		if n.vm != nil {
			for _, what := range n.vm.Unmet() {
				v.Divergences = append(v.Divergences,
					operator.Divergence{Kind: operator.HostBoot, Where: mo.computer, What: what})
			}
		}
		if set := mo.ipmi(); set != nil {
			ctl := n.current()
			channel, _ := ctl.IPMITable(context.Background(), nil).Channel()
			limitNow(v.Source, set.Channel, channel.Limit)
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

// requests are the requests of every surface, in the order they came.
func (n *Node) requests() []operator.Request {
	log := n.current().Requests()
	out := make([]operator.Request, len(log))
	for k, e := range log {
		if e.Redfish != nil {
			out[k] = requested(*e.Redfish)
			continue
		}
		i := ipmiLogged(*e.IPMI)
		out[k] = operator.Request{At: i.At, Done: i.Done, IPMI: &i.IPMIRequest}
	}
	return out
}

func (n *Node) redfishLog() []operator.Request { return listed(n.current().Log(), requested) }

func (n *Node) ipmiLog() []operator.IPMILogged { return listed(n.current().IPMILog(), ipmiLogged) }

// readable is a log that is read with no error.
func readable[R any](log func() []R) func() ([]R, error) {
	return func() ([]R, error) { return log(), nil }
}

func listed[E, R any](log []E, row func(E) R) []R {
	out := make([]R, len(log))
	for k, e := range log {
		out[k] = row(e)
	}
	return out
}

func requested(e controller.LogEntry) operator.Request {
	return operator.Request{Method: e.Method, Path: e.Path, Query: e.RawQuery, Auth: e.Auth, Status: e.Status,
		At: e.At, Done: e.Done, Fault: e.Fault, Pinned: e.Pinned}
}

func ipmiLogged(e controller.IPMIRequest) operator.IPMILogged {
	r := operator.IPMIRequest{Channel: e.Channel, Session: e.Session, Privilege: e.Privilege, NetFn: e.NetFn, Command: e.Command,
		Length: e.Length, Fault: e.Fault}
	if !e.Lost {
		r.Code = &e.Code
	}
	return operator.IPMILogged{At: e.At, Done: e.Done, IPMIRequest: r}
}

// maxUnmodelled is the most unmodelled writes a node lists, as each of its controllers does.
const maxUnmodelled = 1024

// unmodelled are the node's unmodelled writes across its lives, and how many found no room in the list.
func (n *Node) unmodelled() ([]operator.Unmodelled, int) {
	n.mu.Lock()
	l, rows, over := n.life, slices.Clone(n.carried), n.unlisted
	n.mu.Unlock()
	if rows == nil {
		rows = []operator.Unmodelled{}
	}
	cs := l.controllers()
	for _, id := range slices.Sorted(maps.Keys(cs)) {
		rows, over = folded(rows, over, cs[id].Unmodelled(), cs[id].Unlisted())
	}
	return rows, over
}

// carry keeps the unmodelled writes, and the count of request-log entries given way, of a controller the node replaces
// within its life.
func (n *Node) carry(us []controller.Unmodelled, unlisted, dropped int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.carried, n.unlisted = folded(n.carried, n.unlisted, us, unlisted)
	n.dropped += dropped
}

// folded is rows and over with us and unlisted added: a write already listed counted again, a new one listed while
// there is room, and counted over the list's bound when there is none.
func folded(rows []operator.Unmodelled, over int, us []controller.Unmodelled, unlisted int) (
	[]operator.Unmodelled, int) {
	over += unlisted
	for _, u := range us {
		i := slices.IndexFunc(rows, func(r operator.Unmodelled) bool {
			return r.Method == u.Method && r.Path == u.Path && r.Property == u.Property
		})
		switch {
		case i >= 0:
			rows[i].Count += u.Count
		case len(rows) < maxUnmodelled:
			rows = append(rows, operator.Unmodelled{Method: u.Method, Path: u.Path, Property: u.Property, Count: u.Count})
		default:
			over += u.Count
		}
	}
	return rows, over
}
