// SPDX-License-Identifier: BSD-3-Clause

package compare

import (
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/binding"
	"github.com/sineferro/roost/platform/literal"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/signal"
	"github.com/sineferro/tyto/node/blueprint"
)

// sampling is what a compare holds of the signals of a tree, so that the first sample its node takes is told from the
// capture by what the tree states and by nothing that a draw or the time makes.
type sampling struct {
	signals map[string]platform.Signal // the tree's, stilled
	apart   map[string]map[string]bool // by path and pointer, the places captured at another instant than their quantity
	outside []string                   // the ids of the signals that draw from a range the capture lies outside
}

// samplingOf is the sampling of the start res. Its signals are the tree's, but that a count stands, and that one that
// draws, or reads one that draws or counts, reads as captured.
func samplingOf(res *admission.Resolved, clk clock.Clock) (*sampling, error) {
	signals := res.Platform().Hardware.Signals
	if len(signals) == 0 {
		return &sampling{}, nil
	}
	tree := recorded.New(res.Store())
	bp, err := blueprint.Of(res, tree, nil)
	if err != nil {
		return nil, err
	}
	mo, err := bp.Model(res, tree, blueprint.Settings{Clock: clk, Index: 1, Seed: []byte("compare"),
		NextID: func() int { return 0 }})
	if err != nil {
		return nil, err
	}
	defer mo.Machine.Stop()
	start := mo.Machine.View()
	defs := make(map[string]string, len(signals))
	for id, s := range signals {
		defs[id] = s.From
	}
	g, err := signal.Compile(defs)
	if err != nil {
		return nil, err
	}
	// The start holds a text for a signal that no place of the capture shows, too: what the capture shows is what was bound.
	captured := func(k statekey.Key) string {
		if _, shown := mo.Binding.State[k]; !shown {
			return ""
		}
		return textOf(start, k)
	}
	s := &sampling{signals: stilled(signals, g, captured), apart: map[string]map[string]bool{}}
	floored := map[statekey.Key]bool{}
	for _, r := range mo.Binding.Rows {
		k, _ := r.Source.Key()
		if r.Apart || r.Surface == profile.Report && k.Class() == statekey.QuantityKey && !shows(r.Held, captured(k)) {
			if s.apart[r.Path] == nil {
				s.apart[r.Path] = map[string]bool{}
			}
			s.apart[r.Path][r.Pointer] = true
		}
		if r.Transform == binding.Floor {
			floored[k] = true
		}
	}
	s.outside, err = outside(signals, g, start, captured, floored)
	return s, err
}

// shows says whether held, a report entry's captured value, is what the entry shows of the number text.
func shows(held, text string) bool {
	shown, ok := literal.Number(profile.AsCaptured, []byte(held), text)
	return !ok || string(shown) == held
}

// live is l, but that a place of s apart from its quantity moves to it at the first sample, its resource's tags with it.
func (s *sampling) live(l Live) Live {
	return func(path string) Moving {
		m, apart := l(path), s.apart[path]
		if m.Whole || apart == nil {
			return m
		}
		body := m.Body
		return Moving{Heads: []string{"ETag", "Content-Length"}, Body: func(captured []byte) func(jsondoc.Change) bool {
			moves := func(jsondoc.Change) bool { return false }
			if body != nil {
				moves = body(captured)
			}
			return func(c jsondoc.Change) bool {
				return c.Kind == string(Value) && (c.Pointer == "/@odata.etag" || apart[c.Pointer]) || moves(c)
			}
		}}
	}
}

// stilled is signals, compiled as g, with what only time or a draw moves held as captured.
func stilled(signals map[string]platform.Signal, g *signal.Graph, captured func(statekey.Key) string) map[string]platform.Signal {
	out, order := maps.Clone(signals), g.Order()
	for _, i := range g.Moving() {
		from := defined(captured(statekey.Quantity(order[i])))
		if _, counter := g.Zero(order[i]); counter {
			from = "counter(0)"
		}
		// A captured number that no definition can hold leaves its signal moving, as does none.
		if _, err := signal.Compile(map[string]string{order[i]: from}); err == nil {
			out[order[i]] = platform.Signal{From: from}
		}
	}
	return out
}

// outside are the ids, sorted, of those of signals, compiled as g, that draw, or read one that draws, from a range that
// cannot give what was captured, as the decimals of that show it, with the regions as start holds them; floored are the
// quantities a place shows floored. A count, and a signal that reads one, has no range: one capture does not show how far
// it had counted.
func outside(signals map[string]platform.Signal, g *signal.Graph, start machine.Instant, captured func(statekey.Key) string,
	floored map[statekey.Key]bool) ([]string, error) {
	order := g.Order()
	var ends [2]map[string]string
	for i, sign := range []string{"-", ""} {
		defs := make(map[string]string, len(signals))
		for id, s := range signals {
			defs[id] = drawn(s.From, sign)
		}
		end, err := signal.Compile(defs)
		if err != nil {
			return nil, err
		}
		t := signal.Sampling{On: func(region string) bool {
			on := textOf(start, statekey.Key(region))
			return on == statekey.PowerOn || on == statekey.Main
		}}
		for _, id := range end.Order() {
			_, counter := g.Zero(id)
			t.Live = append(t.Live, !counter)
		}
		ends[i] = map[string]string{}
		for at, text := range end.Sampler().Sample(t) {
			ends[i][end.Order()[at]] = text
		}
	}
	var out []string
	for _, i := range g.Moving() {
		k := statekey.Quantity(order[i])
		if !reaches(ends[0][order[i]], ends[1][order[i]], captured(k), floored[k]) {
			out = append(out, order[i])
		}
	}
	slices.Sort(out)
	return out, nil
}

// reaches says whether a number from least to most shows as text in the decimals of text, or floored; it does where any of
// them is no number.
func reaches(least, most, text string, floored bool) bool {
	if floored {
		least, _ = literal.Floored(least)
	}
	low, isLow := literal.Number(profile.AsCaptured, []byte(text), least)
	high, isHigh := literal.Number(profile.AsCaptured, []byte(text), most)
	if !isLow || !isHigh {
		return true
	}
	var at [3]big.Rat
	for i, n := range []string{string(low), text, string(high)} {
		if _, ok := at[i].SetString(n); !ok {
			return true
		}
	}
	return at[0].Cmp(&at[1]) <= 0 && at[1].Cmp(&at[2]) <= 0
}

// draws is where a definition, which has one draw at most, draws.
var draws = regexp.MustCompile(`\bnoise[ \t]*\(`)

// drawn is def, which compiles, with its draw, if any, at one end of its range: the least where sign is "-", the most
// where it is "".
func drawn(def, sign string) string {
	at := draws.FindStringIndex(def)
	if at == nil {
		return def
	}
	comma, depth := 0, 0
	for i := at[1]; i < len(def); i++ {
		switch c := def[i]; {
		case c == ',' && depth == 0:
			comma = i
		case c == '(':
			depth++
		case c == ')' && depth == 0:
			return def[:at[0]] + "sum(" + def[at[1]:comma+1] + sign + strings.Trim(def[comma+1:i], " \t-") + def[i:]
		case c == ')':
			depth--
		}
	}
	return def
}

// defined is the number text in no more decimals than a definition takes.
func defined(text string) string {
	const decimals = 6
	if _, fraction, _ := strings.Cut(text, "."); len(fraction) > decimals {
		if v, ok := new(big.Rat).SetString(text); ok {
			return v.FloatString(decimals)
		}
	}
	return text
}

// textOf is what at holds valid at k, "" for nothing.
func textOf(at machine.Instant, k statekey.Key) string {
	if v, ok := at.Value(k); ok && v.Validity == machine.Valid {
		return v.Text
	}
	return ""
}

// beforeSample is the last instant before the first whole second past at, on which a machine samples its signals.
func beforeSample(at time.Time) time.Time { return at.Truncate(time.Second).Add(time.Second - 1) }
