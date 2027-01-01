// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"cmp"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
)

// Derived are the limits of a signal that has none in the hardware, which whoever builds the machine judges.
type Derived struct {
	Rule platform.LimitRule // its numbers
	// Upper and Lower are the hystereses that the upper and the lower limits start with, "0" for none.
	Upper, Lower string
	// Falls has the upper limits be passed by a falling reading, so that they are the lesser numbers.
	Falls bool
	// Uneven is of limits that can tell no hysteresis but the one that they start with.
	Uneven bool
	// Passed says what platform.Passed says of the hardware's, of one of these limits.
	Passed func(limit string, reading, number, hysteresis int64, stood bool) bool
}

// Limit is one limit of a signal, and the hysteresis that it starts with, "" for none.
type Limit struct{ Signal, Limit, Hysteresis string }

// Limits are the limits of the machine's signals, those of the hardware and the derived ones.
func (m *Core) Limits() []Limit {
	var out []Limit
	for i := range m.sig.limited {
		l := &m.sig.limited[i]
		for _, p := range l.limits {
			first := l.rule.Hysteresis.Text
			if l.derived != nil && p.hysteresis != 0 {
				first = p.band
			}
			out = append(out, Limit{l.signal, p.word, first})
		}
	}
	return out
}

// band is the hysteresis that the limits of a side start with.
func (l *limited) band(side string) string {
	switch {
	case l.derived == nil:
		return cmp.Or(l.rule.Hysteresis.Text, "0")
	case side == statekey.UpperHysteresis:
		return l.derived.Upper
	}
	return l.derived.Lower
}

func (l *limited) falls() bool { return l.derived != nil && l.derived.Falls }

// beyond says whether n is past the limit p at the number at, with a hysteresis, where stood says whether it was before. All
// are in millionths.
func (l *limited) beyond(p *limitPlan, n, at, hysteresis int64, stood bool) bool {
	if l.derived == nil {
		return platform.Passed(p.word, n, at, hysteresis, stood)
	}
	return l.derived.Passed(p.word, n, at, hysteresis, stood)
}
