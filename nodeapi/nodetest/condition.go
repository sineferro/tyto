// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"testing"

	"github.com/sineferro/tyto/nodeapi"
)

// ConditionPlatform is the platform of ConditionRoost that shows the health of Detector.
const (
	ConditionPlatform = "riser"
	Detector          = "accel1"
)

// ConditionRoost is a copy of tyto's test roost in which a condition on Detector outlasts an AC cycle.
func ConditionRoost(t *testing.T, tyto, roost string) string {
	t.Helper()
	return changed(t, tyto, roost, ConditionPlatform, "\n  conditionClearedOn: [ac-cycle]\n", "\n")
}

// TakesCondition runs how a node is told what a detector of it finds, on a rig where it finds nothing, and where what it finds
// outlasts an AC cycle.
func TakesCondition(t *testing.T, start Rig, detector string) {
	r, key := &rig{t, start}, detector+".health"
	find := func(health string) nodeapi.Act {
		return nodeapi.Act{Name: "machine-condition", Body: map[string]string{"component": detector, "health": health}}
	}
	r.holds(map[string]string{key: "ok"})
	seq, saved := need(r, r.Node.Machine).Seq, need(r, r.Node.Snapshot)
	r.do(find("warning"), find("warning"), find("critical"))
	if got, _ := r.changed(seq, key); len(got) != 2 || got[0] != "warning" || got[1] != "critical" {
		r.Errorf("its changes show %q, want each health once", got)
	}
	r.do(loss(r.Feed), restore(r.Feed))
	r.holds(map[string]string{key: "critical"})
	r.do(find("ok"))
	r.holds(map[string]string{key: "ok"})
	r.do(find("critical"))
	if err := r.Node.Restore(r.Context(), saved); err != nil {
		r.Fatal(err)
	}
	r.holds(map[string]string{key: "ok"})
}
