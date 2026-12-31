// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"cmp"
	"math"
	"strconv"
	"strings"

	"github.com/sineferro/roost/platform/physics"
	"github.com/sineferro/roost/platform/signal"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/heat"
)

// wattsApart is what a part's captured watts may be off from what its load gives, as a part of the most that it draws.
const wattsApart = 0.1

// loadless is the remark on the parts that the capture shows at work while their loads say otherwise, nil for none: a node starts
// with the captured watts and leaves them as soon as anything changes.
func (mo *Model) loadless() []Remark {
	if mo.pl.Physics == nil {
		return nil
	}
	dev, err := heat.New(mo.pl.Physics)
	if err != nil {
		return nil // the machine has been refused for it
	}
	view := mo.Machine.View()
	var loads, never []string
	for i := range mo.pl.Physics.Parts {
		p := &mo.pl.Physics.Parts[i]
		captured, _, is := signal.Number(mo.start[statekey.Quantity(p.Tells[physics.Power])])
		load, ok := numberAt(view, p.Load)
		on, has := mo.start[cmp.Or(statekey.Key(p.While), statekey.Region(p.Name, statekey.PowerRegion))]
		if !is || !ok || has && on != statekey.PowerOn && on != statekey.Main {
			continue
		}
		watts, warm := float64(captured)/signal.Unit, p.LeaksFrom
		if at, ok := numberAt(view, p.Tells[physics.Temperature]); ok {
			warm = at
		}
		gives := func(load float64, capped bool) float64 {
			w, err := dev.Watts(i, warm, func(id string) float64 {
				n, ok := numberAt(view, id)
				switch {
				case id == p.Load:
					return load
				case id == p.Cap && (!ok || !capped):
					return math.Inf(1)
				}
				return n
			})
			if err != nil {
				return math.NaN()
			}
			return w
		}
		far := func(load float64) bool { return !(math.Abs(watts-gives(load, true)) <= wattsApart*max(p.Busy, watts)) }
		// Without a cap the draw is on a line from that of no load to that of a load of 1.
		still := gives(0, false)
		switch by := (watts - still) / (gives(1, false) - still); {
		case !far(load):
		case !(by >= 0) || by > 1 && p.Busy != 1 || far(by):
			never = append(never, p.Name)
		default:
			loads = append(loads, p.Load+" "+strconv.FormatFloat(by, 'f', 2, 64))
		}
	}
	var out []Remark
	if loads != nil {
		out = append(out, Remark{Text: "has parts that draw other watts in the capture than their loads give, so they leave " +
			"those once anything changes: have the loads start from what gives them, " + strings.Join(loads, ", ")})
	}
	if never != nil {
		out = append(out, Remark{Text: "has parts that draw watts in the capture that no load gives them: " +
			strings.Join(never, ", ")})
	}
	return out
}

func numberAt(view machine.Instant, id string) (float64, bool) {
	v, _ := view.Value(statekey.Quantity(id))
	n, _, ok := signal.Number(v.Text)
	return float64(n) / signal.Unit, ok && id != "" && v.Validity == machine.Valid
}
