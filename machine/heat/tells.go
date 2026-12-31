// SPDX-License-Identifier: BSD-3-Clause

package heat

import (
	"cmp"
	"slices"

	"github.com/sineferro/roost/platform/physics"
	"github.com/sineferro/updraft/inside"
)

// tell is a signal and what it is told.
type tell struct {
	signal string
	edge   bool // whether that crosses the edge of the device
	of     func(output) float64
}

// output is what a step came to, and the speeds that the movers had in it.
type output struct {
	*inside.Output
	speed []float64
}

// tellsOf are the signals that d tells and what each is told, sorted by signal.
func tellsOf(d *physics.Device) []tell {
	var out []tell
	edge := true
	add := func(signals map[string]string, of map[string]func(output) float64) {
		for word, signal := range signals {
			out = append(out, tell{signal, edge, of[word]})
		}
	}
	add(d.Tells, map[string]func(output) float64{
		physics.Draw: func(o output) float64 {
			sum := 0.0
			for _, watts := range o.Power.Feeds {
				sum += watts
			}
			return sum
		},
		physics.Exhaust: func(o output) float64 { return o.Edge.Exhaust },
		physics.Shed:    func(o output) float64 { return o.Edge.Shed },
		physics.Speed:   func(o output) float64 { return o.Edge.Speed },
	})
	for i, f := range d.Feeds {
		add(f.Tells, map[string]func(output) float64{
			physics.Draw: func(o output) float64 { return o.Power.Feeds[i] },
		})
	}
	for i, c := range d.Coolant {
		add(c.Tells, map[string]func(output) float64{
			physics.Flow:   func(o output) float64 { return o.Coolant[i].Flow * litresAMinute },
			physics.Outlet: func(o output) float64 { return o.Coolant[i].Outlet },
			physics.Heat:   func(o output) float64 { return o.Edge.Coolant[i].Heat },
			physics.Passes: func(o output) float64 { return o.Edge.Coolant[i].Passes * litresAMinute },
		})
	}
	edge = false
	for i, a := range d.Air.Streams {
		add(a.Tells, map[string]func(output) float64{
			physics.Flow:   func(o output) float64 { return o.Air[i].Flow * cubicMetresAMinute },
			physics.Outlet: func(o output) float64 { return o.Air[i].Outlet },
		})
	}
	for i, p := range d.Parts {
		add(p.Tells, map[string]func(output) float64{
			physics.Temperature: func(o output) float64 { return o.Parts[i].Temperature },
			physics.Inlet:       func(o output) float64 { return o.Parts[i].Inlet },
			physics.Power:       func(o output) float64 { return o.Power.Parts[i].Watts },
			physics.Clock:       func(o output) float64 { return o.Power.Parts[i].Clock },
		})
	}
	for i, m := range d.Movers {
		add(m.Tells, map[string]func(output) float64{
			physics.Rotation: func(o output) float64 { return m.Rotation * o.speed[i] },
			physics.Power:    func(o output) float64 { return o.Power.Movers[i] },
		})
	}
	for i, s := range d.Supplies {
		add(s.Tells, map[string]func(output) float64{
			physics.Temperature: func(o output) float64 { return o.Supplies[i].Temperature },
			physics.Inlet:       func(o output) float64 { return o.Supplies[i].Inlet },
			physics.Draw:        func(o output) float64 { return o.Power.Supplies[i].Drawn },
			physics.Given:       func(o output) float64 { return o.Power.Supplies[i].Given },
			physics.Load:        func(o output) float64 { return o.Power.Supplies[i].Load },
		})
	}
	slices.SortFunc(out, func(a, b tell) int { return cmp.Compare(a.signal, b.signal) })
	return out
}
