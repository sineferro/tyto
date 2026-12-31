// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/binding"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/operator"
)

// said is a difference in words, to be read after the name of the set's file.
func said(d generate.Difference) string {
	word := func(health string) string {
		return statekey.Rendered(statekey.Region(statekey.Unit, statekey.HealthRegion), health)
	}
	if d.By == "" {
		return fmt.Sprintf("row %d shows %s of %s, whose alarms give %s at the start: a node keeps what is shown as a cause of "+
			"its own", d.Row, word(d.Shown), d.Of, word(d.Given))
	}
	return fmt.Sprintf("row %d shows %s of %s, which is %s at the start by %s: a node serves that", d.Row, word(d.Shown), d.Of,
		word(d.Given), d.By)
}

// contradicted are the remarks on the healths that the capture shows and that the alarms of the hardware do not give.
func (mo *Model) contradicted() []Remark {
	var out []Remark
	for _, d := range mo.unlike {
		controller, _, _ := strings.Cut(d.Set, "/")
		out = append(out, Remark{Controller: controller, Text: said(d), Captured: true})
	}
	return out
}

// contradictions are the same as the status lists them.
func (mo *Model) contradictions() []operator.Divergence {
	var out []operator.Divergence
	for _, d := range mo.unlike {
		out = append(out, operator.Divergence{Kind: operator.CapturedHealth, Where: "controllers/" + d.Set + ".yaml",
			What: said(d)})
	}
	return out
}

// unread are the remarks on the sensors that show the health that their limits give beside a reading, where nothing says how the
// controller shows a sensor that reads nothing: the captured reading then stays, with the health of one that is past no limit.
func (c *Composition) unread() []Remark {
	sensors := map[string][]string{}
	for _, r := range c.mo.Binding.Rows {
		id, ok := binding.LimitedSignal(string(r.Source))
		if ok && slices.ContainsFunc(c.binding.At(r.Path), func(b controller.BoundProperty) bool {
			return b.Key == statekey.Quantity(id) && !b.Null && b.Invalid.State == "" &&
				(b.Invalid.Reading == 0 || b.Invalid.Reading == profile.Last) &&
				(b.Invalid.Resource == 0 || b.Invalid.Resource == profile.Kept)
		}) && !slices.Contains(sensors[r.Controller], id) {
			sensors[r.Controller] = append(sensors[r.Controller], id)
		}
	}
	var out []Remark
	for _, id := range slices.Sorted(maps.Keys(sensors)) {
		slices.Sort(sensors[id])
		out = append(out, Remark{Controller: cmp.Or(id, string(answerer.BMC)), Text: "shows the health that the limits of " +
			strings.Join(sensors[id], ", ") + " give, and its family no form for a sensor that reads nothing, which keeps its " +
			"captured reading and is OK: state bodies.invalid in the family"})
	}
	return out
}

// unrolled is the remark on the parts whose health alarms worsen, and which the only computer does not carry.
func (mo *Model) unrolled() []Remark {
	parts := mo.Machine.Unrolled()
	if len(parts) == 0 {
		return nil
	}
	return []Remark{{Text: "has alarms of parts that its statechart puts below no computer, so that the " +
		"health-rollup of the computer never tells of them: " + strings.Join(parts, ", ")}}
}
