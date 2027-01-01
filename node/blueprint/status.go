// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/physics"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
)

// sourced are the values a modelled node runs on that no capture supplied: the host's and the BMC's timings as
// the platform states them, or by default, and the regions nothing set.
func (mo *Model) sourced() []profile.Sourced {
	return slices.Concat(mo.derived.Rows, mo.pl.Hardware.InventedLimits(), inventedPhysics(mo.pl.Physics), mo.unset,
		[]profile.Sourced{mo.derived.Boot})
}

// inventedPhysics are the numbers of the platform's physics that nobody published or measured, by what they are of. After a thing
// that states some numbers and leaves out others, those it leaves out are named.
func inventedPhysics(d *physics.Device) []profile.Sourced {
	if d == nil || d.Silent {
		return nil
	}
	var out []profile.Sourced
	of := func(what string, count int, at func(i int) (name string, from physics.Source)) {
		var says []string
		for i := range count {
			switch name, from := at(i); {
			case from.From == platform.Invented:
				says = append(says, name)
			case len(from.Filled) > 0:
				says = append(says, name+" ("+strings.Join(from.Filled, " ")+")")
			}
		}
		if says != nil {
			out = append(out, profile.Sourced{Name: "physics of the " + what, Value: strings.Join(says, ", "),
				From: profile.Provisional})
		}
	}
	of("air", 1+len(d.Air.Streams), func(i int) (string, physics.Source) {
		if i == 0 {
			return "the case", d.Air.Source
		}
		return d.Air.Streams[i-1].Name, d.Air.Streams[i-1].Source
	})
	of("coolant", len(d.Coolant), func(i int) (string, physics.Source) { return d.Coolant[i].Name, d.Coolant[i].Source })
	of("parts", len(d.Parts), func(i int) (string, physics.Source) { return d.Parts[i].Name, d.Parts[i].Source })
	of("fans and pumps", len(d.Movers), func(i int) (string, physics.Source) { return d.Movers[i].Name, d.Movers[i].Source })
	of("supplies", len(d.Supplies), func(i int) (string, physics.Source) { return d.Supplies[i].Name, d.Supplies[i].Source })
	return out
}

// Unstated is why a node is unvalidated whose combination of levels and versions no capture shows.
const Unstated = "no capture was taken in this combination"

// Now adds to v, which Validity gave for a life of the model, what status says of the model as its machine is now, at the time
// now on the node's clock. held is the row of a node at a bundle that does not state the firmware its machine holds, nil for
// none.
func (mo *Model) Now(v *operator.Validity, now time.Time, held *operator.Unvalidated) {
	if u := mo.unvalidated(held); u != nil {
		v.Unvalidated = append(v.Unvalidated, *u)
	}
	v.Fixtures = mo.fixtures(now)
	v.Divergences = append(v.Divergences, mo.divergences()...)
}

// unvalidated is the row that says no capture covers the combination the node runs, with the host as it is, or nil when
// one does; held is the row of a node at a bundle that does not state the firmware its machine holds, which then says it.
func (mo *Model) unvalidated(held *operator.Unvalidated) *operator.Unvalidated {
	if held != nil {
		return held
	}
	key := statekey.Region(mo.Computer, statekey.PowerRegion)
	on, _ := mo.Machine.View().Value(key)
	if mo.pl.Covered() && statekey.Rendered(key, on.Text) == mo.hostPower {
		return nil
	}
	var levels []string
	for _, c := range slices.Sorted(maps.Keys(mo.pl.Bundle.Controllers)) {
		levels = append(levels, c+" "+mo.pl.Bundle.Controllers[c])
	}
	return &operator.Unvalidated{Controller: "node", Key: strings.Join(levels, ", "),
		Why: Unstated}
}

// fixtures are the captures each controller's set was taken from, aged on the node clock now.
func (mo *Model) fixtures(now time.Time) []operator.Fixture {
	var out []operator.Fixture
	for _, id := range slices.Sorted(maps.Keys(mo.pl.Sets)) {
		_, level, _ := strings.Cut(mo.pl.Sets[id].ID, "/")
		level, _, _ = strings.Cut(level, "/")
		out = append(out, operator.Fixture{Controller: id, Level: level, Taken: mo.taken, Age: now.Sub(mo.taken).String()})
	}
	return out
}

// divergences are the platform's register of stated differences.
func (mo *Model) divergences() []operator.Divergence {
	var out []operator.Divergence
	if n := mo.Machine.OutOfRange(); n > 0 {
		out = append(out, operator.Divergence{Kind: operator.OutOfRange, Count: int(min(n, math.MaxInt32)), Where: mo.Computer})
	}
	out = append(out, mo.contradictions()...)
	view := mo.Machine.View()
	if mo.alarmsOff {
		out = append(out, operator.Divergence{Kind: operator.AlarmsOff})
	}
	for _, a := range view.Alarms() {
		if a.Given {
			out = append(out, operator.Divergence{Kind: operator.AlarmGiven, Where: a.Name, What: givenAs(a)})
		}
	}
	for _, c := range slices.Sorted(maps.Keys(mo.pl.Hardware.Computers)) {
		if part, ok := view.Value(statekey.Region(c, statekey.SettingsEmptied)); ok {
			out = append(out, operator.Divergence{Kind: operator.SettingsEmptied, Where: c, What: part.Text})
		}
	}
	for _, id := range slices.Sorted(maps.Keys(mo.pl.Divergences.Entries)) {
		d := mo.pl.Divergences.Entries[id]
		out = append(out, operator.Divergence{Kind: id, Where: d.Path, What: d.What, From: d.From})
	}
	return out
}

// givenAs is what an operator made of a.
func givenAs(a machine.Alarm) string {
	switch {
	case !a.On():
		return "off"
	case a.Own:
		return "changed"
	}
	return "set"
}

// uncalibrated is the row naming the capacity values of p no capture calibrated, or nil when every one was.
func uncalibrated(p profile.Profile) []operator.Uncalibrated {
	var vals []string
	for _, v := range []struct {
		name string
		from profile.From
	}{{"session cap", p.Sessions.Cap.From}, {"connection cap", p.Listener.Conns.From},
		{"socket guard", p.Listener.Guard.From}} {
		if v.from != profile.Capture {
			vals = append(vals, v.name)
		}
	}
	if len(vals) == 0 {
		return nil
	}
	return []operator.Uncalibrated{{Controller: string(answerer.BMC), Values: vals}}
}

// The names of the profile's rows that an answer of the capture stands in for.
const (
	pageRow    = "not-found page"
	headRow    = " error head" // after its form
	relayedRow = "relayed "    // before the name of a relayed controller's
)

// unsupplied are the profile's values in use that no answer of the capture stands in for.
func (c *Composition) unsupplied() []profile.Sourced {
	scope := profile.Scope{Modelled: c.mo != nil, IPMI: c.mo.ipmi() != nil}
	own := c.t.Source(answerer.BMC)
	_, page := own.Example(profile.Page)
	supplied := map[[2]string]bool{{"", pageRow}: page || !paged(c.p.Errors)} // by controller and name
	for _, r := range c.answered {
		scope.Relays = append(scope.Relays, r.ID)
	}
	for _, f := range []profile.Form{profile.Page, profile.Empty, profile.Redfish} {
		_, supplied[[2]string{"", f.String() + headRow}] = own.Example(f)
		for _, id := range scope.Relays {
			_, supplied[[2]string{id, relayedRow + f.String() + headRow}] = c.t.Source(answerer.ID(id)).Example(f)
		}
	}
	return slices.DeleteFunc(c.p.Sourced(scope), func(s profile.Sourced) bool {
		return supplied[[2]string{s.Controller, s.Name}]
	})
}

// Validity is what status says of the life whose BMC is ctl.
func (c *Composition) Validity(ctl *controller.Sim) operator.Validity {
	rep, sel := c.res.Report(), c.res.Profile()
	v := operator.Validity{Mode: operator.Mode{Run: operator.RunReplay}, Unknown: rep.Unknown, Uncalibrated: uncalibrated(c.p)}
	if c.mo != nil {
		v.Mode.Run = operator.RunModelled
	}
	for _, w := range rep.Warnings {
		v.Warnings = append(v.Warnings, w.String())
	}
	for _, r := range c.Remarks {
		if r.Family != "" {
			v.Warnings = append(v.Warnings, "families/"+r.Family+".yaml "+r.Text)
		}
	}
	if sel.Why != "" {
		v.Unvalidated = []operator.Unvalidated{{Controller: "bmc", Key: sel.Key, Why: sel.Why}}
	}
	sourced := slices.Clip(c.sourced)
	if c.life.PinWrites {
		sourced = append(sourced, profile.Sourced{Name: "pinned write answer", Value: "204 with no body",
			From: profile.Provisional})
	}
	if c.life.Generated {
		sourced = append(sourced, profile.Sourced{Name: "accounts", Value: "1 generated Administrator", From: "generated"})
	}
	for _, s := range sourced {
		v.Source = append(v.Source, operator.Sourced{Controller: cmp.Or(s.Controller, string(answerer.BMC)), Name: s.Name,
			Value: s.Value, From: string(s.From)})
	}
	declared := c.t.Store().Defects()
	for _, at := range slices.Sorted(maps.Keys(declared)) {
		path, _, _ := strings.Cut(at, "?")
		v.Source = append(v.Source, operator.Sourced{Controller: string(c.t.Owner(path)), Name: "captured defect",
			Value: at + " " + string(declared[at]), From: "capture"})
	}
	if i := c.mo.ipmi(); i != nil {
		v.Source = append(v.Source, bootRow(i.Boot, ctl.BootFlags()))
		v.Source = append(v.Source, lanRows(ctl.IPMI().LANPlaced())...)
		v.Source = append(v.Source, c.mo.selRows(ctl)...)
	}
	return v
}

// paged says whether errs answers any path not found with the not-found page.
func paged(errs profile.Errors) bool {
	return errs.NotFound.V == profile.Page || slices.ContainsFunc(slices.Collect(maps.Values(errs.Members)),
		func(f profile.Value[profile.Form]) bool { return f.V == profile.Page })
}
