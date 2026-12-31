// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/nodeapi"
)

// Choice is the choice of a part on the platform levels of ChoiceRoost, asserted at first and released.
const Choice = "slot.perst"

// ChoiceRoost is a copy of tyto's test roost in which platform levels has Choice.
func ChoiceRoost(t *testing.T, tyto, roost string) string {
	t.Helper()
	return changed(t, tyto, roost, "levels", "\ncomponents:\n", `
components:
  slot: {kind: slot, choices: {perst: {values: [asserted, released], realisedBy: none}}}
`)
}

// TakesChoice runs how a node takes the value of a choice, asserted or released, on a rig whose node was given none yet.
func TakesChoice(t *testing.T, start Rig, choice string) {
	r, key := &rig{t, start}, choice+".active"
	component, own, _ := strings.Cut(choice, ".")
	choose := func(name, value string) nodeapi.Act {
		return nodeapi.Act{Name: "machine-choose", Body: map[string]string{"component": component, "choice": name,
			"slot": "active", "value": value}}
	}
	m := need(r, r.Node.Machine)
	if v := m.State[key].Text; v != "asserted" {
		r.Errorf("it starts at %q", v)
	}
	r.do(choose(own, "released"), choose(own, "released"), choose(own, "asserted"))
	if got, _ := r.changed(m.Seq, key); len(got) != 2 || got[0] != "released" || got[1] != "asserted" {
		r.Errorf("its changes show %q, want each value once", got)
	}
	r.refused("what is no choice", r.Node.Do(r.Context(), choose("no-choice", "released")), 400, "invalid")
	r.refused("what is no value of it", r.Node.Do(r.Context(), choose(own, "other")), 400, "invalid")
	for what, body := range map[string]map[string]any{
		"no value":         {"component": component, "choice": own, "slot": "active"},
		"no slot":          {"component": component, "choice": own, "value": "released"},
		"an unknown key":   {"component": component, "choice": own, "slot": "active", "value": "released", "more": 1},
		"a key in capital": {"component": component, "choice": own, "slot": "active", "Value": "released"},
	} {
		r.refused(what, r.Node.Do(r.Context(), nodeapi.Act{Name: "machine-choose", Body: body}), 400, "bad-body")
	}
	r.do(loss(r.Feed), choose(own, "released"))
	r.holds(map[string]string{key: "released"})
}
