// SPDX-License-Identifier: BSD-3-Clause

package fake

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/sineferro/tyto/nodeapi"
)

// maxAhead is the furthest ahead that a tyto node takes an entry.
const maxAhead = 30 * 24 * time.Hour

// Schedule gives the entry's id, act and due, which is all that a node answers. Entries gives the rest.
func (n *Node) Schedule(ctx context.Context, at time.Time, a nodeapi.Act) (nodeapi.Entry, error) {
	return call(ctx, n, func() (nodeapi.Entry, error) {
		now := n.now()
		do, refused := n.act(a)
		switch {
		case refused == noSuchAct:
			return nodeapi.Entry{}, answer{status: 400, reason: "no-act"}.err()
		case do == nil:
			return nodeapi.Entry{}, refused.err()
		case a.Name == "clock-scale" && n.cfg.Guest:
			return nodeapi.Entry{}, guestClock.err()
		case at.Sub(now) > maxAhead:
			return nodeapi.Entry{}, answer{status: 400, reason: "too-late"}.err()
		case at.Before(now):
			at = now
		}
		e := nodeapi.Entry{ID: len(n.entries) + 1, Act: a.Name, Due: at}
		held := &entry{e, do}
		held.State = nodeapi.Pending
		n.entries = append(n.entries, held)
		n.fire()
		return e, nil
	})
}

func (n *Node) Cancel(ctx context.Context, id int) error {
	_, err := call(ctx, n, func() (struct{}, error) {
		i := slices.IndexFunc(n.entries, func(e *entry) bool { return e.ID == id })
		switch {
		case i < 0:
			return struct{}{}, answer{status: 400, reason: "no-entry"}.err()
		case n.entries[i].State != nodeapi.Pending:
			return struct{}{}, answer{status: 409, reason: "not-pending"}.err()
		}
		n.entries[i].State = nodeapi.Cancelled
		n.fire()
		return struct{}{}, nil
	})
	return err
}

// fire does what is due, and has the base clock wake the node for what is due next.
func (n *Node) fire() {
	n.stopTimer()
	e := n.next()
	for ; e != nil && !e.Due.After(n.now()); e = n.next() {
		e.At = n.now()
		a := e.do()
		e.State, e.Status, e.Reason = nodeapi.Fired, a.status, a.reason
		if a.err() != nil {
			e.State = nodeapi.Failed
			n.failed++
			ring(&n.stirred)
		}
	}
	if e != nil && n.scale > 0 {
		n.timer = n.base.AfterFunc(n.until(e.Due), func() {
			n.mu.Lock()
			defer n.mu.Unlock()
			n.fire()
		})
	}
}

func (n *Node) stopTimer() {
	if n.timer != nil {
		n.timer.Stop()
		n.timer = nil
	}
}

// now rounds, so that a scale which no float holds exactly does not leave the clock short of a due time.
func (n *Node) now() time.Time {
	return n.from.Add(time.Duration(math.Round(float64(n.base.Now().Sub(n.baseFrom)) * n.scale)))
}

// until is how long the base clock takes to where now reaches due. It is never zero: a clock.Driven would call back on
// a goroutine of its own, which no Advance waits for.
func (n *Node) until(due time.Time) time.Duration {
	whole := time.Duration(math.Ceil((float64(due.Sub(n.from)) - 0.5) / n.scale))
	return max(whole-n.base.Now().Sub(n.baseFrom), 1)
}
