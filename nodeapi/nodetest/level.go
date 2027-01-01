// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"context"
	"testing"
	"time"

	"github.com/sineferro/tyto/nodeapi"
)

// MovesLevel runs how a node goes to another life, on a rig that needs no link. The bundle is the one that it is to move to.
func MovesLevel(t *testing.T, start Rig, bundle string) {
	r := &rig{t, start}
	r.do(loss(r.Feed), scale(0))
	was := need(r, r.Node.Machine)
	e := r.schedule(was.Now.Add(time.Second), restore(r.Feed))
	before := need(r, func(ctx context.Context) (nodeapi.Changes, error) { return r.Node.Changes(ctx, was.Seq) })
	r.do(nodeapi.Act{Name: "level", Body: map[string]string{"bundle": bundle}})
	m := need(r, r.Node.Machine)
	c := need(r, func(ctx context.Context) (nodeapi.Changes, error) { return r.Node.Changes(ctx, 0) })
	if m.Life != was.Life+1 || c.Life != m.Life || !c.Whole || uint64(len(c.Changes)) != c.Seq {
		r.Errorf("it is of life %d after %d, with %d changes up to %d, whole: %v", m.Life, was.Life, len(c.Changes), c.Seq,
			c.Whole)
	}
	if w, err := r.Node.ChangesWait(r.Context(), m.Seq, before.Mark, nodeapi.MaxWait); err != nil || w.Mark == before.Mark {
		r.Errorf("a wait with the mark of the life before answers %+v, %v", w, err)
	}
	r.holds(map[string]string{nodePower: "ac-off", hostPower: "off"})
	if got := r.entry(e.ID); got.State != nodeapi.Pending {
		r.Errorf("the entry is %+v, want it pending", got)
	}
	r.do(scale(100))
	r.finished(e.ID)
	if got, _ := r.changed(m.Seq, nodePower); len(got) != 1 || got[0] != "standby" {
		r.Errorf("the changes of its new life show the power as %q, want standby", got)
	}
}
