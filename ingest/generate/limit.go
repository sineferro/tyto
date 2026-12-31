// SPDX-License-Identifier: BSD-3-Clause

package generate

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/binding"
	"github.com/sineferro/roost/platform/signal"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/machine"
)

// limits holds what the capture shows to the limits of hw, and what its alarms
// set to the capture, and has the state start at the numbers that it shows of the limits.
func (b *Binding) limits(hw *platform.Hardware, rs []quantity.Resource, stated []platform.StatedRow) error {
	if len(hw.Limits) == 0 && len(hw.Alarms) == 0 {
		return nil
	}
	bound, err := quantity.Expand(rs, stated)
	if err != nil {
		return err
	}
	if err := quantity.CheckPlatformSets(hw, rs, bound); err != nil {
		return err
	}
	// Of a health it speaks after all else, and one that the limits do not give refuses no start.
	if err := quantity.CheckLimits(hw, stated, bound); err != nil && !errors.Is(err, quantity.ErrLimitHealth) {
		return err
	}
	numbers := map[statekey.Key]bool{}
	for id := range hw.Limited() {
		rule, _ := hw.LimitsOf(id)
		for _, l := range rule.Stated() {
			numbers[statekey.LimitNumber(id, l.Limit)] = true
		}
	}
	for _, place := range slices.Sorted(maps.Keys(bound)) {
		s := bound[place]
		if k, _ := s.Source.Key(); numbers[k] {
			x := reading{key: k, path: s.Path, pointer: s.Pointer, text: s.Captured.Text, index: s.Index}
			if err := b.read(x); err != nil {
				return err
			}
		}
	}
	for _, place := range slices.Sorted(maps.Keys(bound)) {
		s := bound[place]
		if id, ok := binding.LimitedSignal(string(s.Source)); ok {
			x := sensor{signal: id, place: place, index: s.Index, shown: healthShown(stated[s.Index], s.Captured.Text)}
			if err := b.standing(hw, id, x.shown); err != nil {
				return err
			}
			b.sensors = append(b.sensors, x)
		}
	}
	for i := range b.sensors {
		x := &b.sensors[i]
		x.given = b.byLimits(hw, x.signal)
	}
	return nil
}

// sensor is a stated row that shows the health that the limits of a signal give, what the capture shows there and what they give
// at the start.
type sensor struct {
	signal, place string
	index         int
	shown, given  string
}

// least is the health that the sensor has whatever the limits give: the captured one where they give a better one at the start.
func (x sensor) least() string {
	if slices.Index(statekey.Healths, x.shown) > slices.Index(statekey.Healths, x.given) {
		return x.shown
	}
	return ""
}

// byLimits is the worst health that a limit gives which the signal id starts past.
func (b *Binding) byLimits(hw *platform.Hardware, id string) string {
	reads, _, ok := signal.Number(b.State[statekey.Quantity(id)])
	rule, _ := hw.LimitsOf(id)
	worst := 0
	for _, l := range rule.Stated() {
		_, stood := b.State[statekey.Limit(id, l.Limit)]
		if ok && platform.Passed(l.Limit, reads, b.numberOf(id, l), rule.Hysteresis.Value(), stood) {
			worst = max(worst, slices.Index(statekey.Healths, statekey.LimitHealth(l.Limit)))
		}
	}
	return statekey.Healths[worst]
}

// numberOf is the number of a limit of the signal id, which the state has where the capture shows it.
func (b *Binding) numberOf(id string, l platform.StatedLimit) int64 {
	if !l.Number.Captured() {
		return l.Number.Value()
	}
	n, _, _ := signal.Number(b.State[statekey.LimitNumber(id, l.Limit)])
	return n
}

// Difference is a health that a stated row shows in the capture and that the rules of the hardware do not give at the start.
type Difference struct {
	Set          string // the id of the row's set
	Row          int    // among the stated rows of the set
	Of           string // the part, the computer or the signal whose health it is
	Shown, Given string // in the words of the machine
	// By says what gives a health that is worse than the one shown, or, being off, does not give the one shown; "" where the one
	// shown is the worse of itself.
	By string
}

// Differences are those between the healths that the capture shows and what a machine that was started from it gives, unlike
// being what that says of its own, in the order of the rows.
func (d Derived) Differences(unlike []machine.Unlike) []Difference {
	var out []Difference
	at := func(index int, of, shown, given, by string) {
		if row, ok := errors.AsType[*quantity.StatedError](d.stated.Refused(&quantity.RowError{Index: index})); ok {
			out = append(out, Difference{row.Set, row.Row, of, shown, given, by})
		}
	}
	for _, x := range d.Binding.sensors {
		by := ""
		if x.least() == "" {
			by = "the limits " + d.pl.Hardware.Limited()[x.signal]
		}
		if x.shown != "" && x.shown != x.given {
			at(x.index, x.signal, x.shown, x.given, by)
		}
	}
	for _, u := range unlike {
		by := ""
		switch {
		case len(u.By) > 0 && u.Key.Name() == statekey.HealthRollup:
			by = "the health of " + strings.Join(u.By, ", ")
		case len(u.By) > 0:
			by = "the alarm " + strings.Join(u.By, ", ")
		case u.Off:
			by = "alarms that are off"
		}
		for _, x := range d.Binding.readings {
			if x.key == u.Key && x.index >= 0 {
				at(x.index, u.Key.Owner(), u.Shown, u.Given, by)
			}
		}
	}
	slices.SortFunc(out, func(a, b Difference) int {
		return cmp.Or(cmp.Compare(a.Set, b.Set), cmp.Compare(a.Row, b.Row), cmp.Compare(a.Of, b.Of))
	})
	return slices.Compact(out)
}

// standing has the state start past the limits by which the signal id is shown at health, where its reading is back from them by
// no more than their hysteresis. Of two that would each give that health the milder one is taken, as nothing shows the other.
func (b *Binding) standing(hw *platform.Hardware, id, health string) error {
	at := slices.IndexFunc(b.readings, func(x reading) bool { return x.key == statekey.Quantity(id) })
	if at < 0 {
		return nil
	}
	x := b.readings[at]
	reads, _, ok := signal.Number(x.text)
	rule, _ := hw.LimitsOf(id)
	for _, limits := range [][]string{{statekey.LowerCaution, statekey.UpperCaution},
		{statekey.LowerCritical, statekey.UpperCritical}, {statekey.LowerFatal, statekey.UpperFatal}} {
		given := statekey.LimitHealth(limits[0])
		if !ok || slices.Index(statekey.Healths, given) > slices.Index(statekey.Healths, health) {
			return nil
		}
		found := false
		for _, limit := range limits {
			l := platform.StatedLimit{Limit: limit, Number: rule.Number(limit)}
			if l.Number == (platform.LimitNumber{}) ||
				!platform.Passed(limit, reads, b.numberOf(id, l), rule.Hysteresis.Value(), true) {
				continue
			}
			found = true
			x.key = statekey.Limit(id, limit)
			if err := b.read(x); err != nil {
				return err
			}
		}
		if found && given == health {
			return nil
		}
	}
	return nil
}

// healthShown is the health that text shows by the words of the row r, "" for none.
func healthShown(r platform.StatedRow, text string) string {
	for _, health := range statekey.Healths {
		if r.Text(health) == text {
			return health
		}
	}
	return ""
}
