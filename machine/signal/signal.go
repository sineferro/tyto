// SPDX-License-Identifier: BSD-3-Clause

package signal

import (
	"hash/fnv"
	"math"
	"math/bits"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/platform/signal"
)

const (
	unit     = signal.Unit // values are held in millionths
	maxValue = signal.Max
	mostTold = maxValue / unit * unit // which every number of decimals can write
)

// Graph is one node's signals, ready to evaluate. It is never changed once compiled.
type Graph struct {
	sigs   []*sig // by place in order
	at     map[string]int
	moving []int // the places of those that move
}

type sig struct {
	*signal.Signal
	moves bool // whether it can read other than it last did with nothing but the tick changed
	swing int64
}

// Compile parses each signal's definition, keyed by signal id, and compiles the graph they make.
func Compile(defs map[string]string) (*Graph, error) {
	g, err := signal.Parse(defs)
	if err != nil {
		return nil, err
	}
	return Of(g), nil
}

// Of is the graph parsed, compiled.
//
// A count of a whole rate that last read a whole number is held to 2^63-1, as wide as the byte and energy counts a part
// keeps; any other stays in the range of a number, and stops at the most it can write. It counts from zero where it read
// nothing. A signal reading a count wider than a number reads nothing.
//
// The signals told are given a value at each tick, by Sampling.Told, so they move.
func Of(parsed *signal.Graph, told ...string) *Graph {
	g := &Graph{at: make(map[string]int, len(parsed.Signals))}
	for i, s := range parsed.Signals {
		moves := moves(s.Expr) || slices.Contains(told, s.ID) ||
			slices.ContainsFunc(s.Inputs, func(in int) bool { return g.sigs[in].moves })
		g.sigs, g.at[s.ID] = append(g.sigs, &sig{Signal: s, moves: moves, swing: g.swing(s.Expr)}), i
		if moves {
			g.moving = append(g.moving, i)
		}
	}
	return g
}

// of is the signal id, and whether the graph has it.
func (g *Graph) of(id string) (*sig, bool) {
	i, ok := g.at[id]
	if !ok {
		return nil, false
	}
	return g.sigs[i], true
}

// Zero is the text a counter resets to, and whether id is a counter.
func (g *Graph) Zero(id string) (string, bool) {
	s, ok := g.of(id)
	if !ok || !s.Counter() {
		return "", false
	}
	return format(0, s.Expr.Scale), true
}

// Order lists every signal, each after the signals it reads; ties go by id.
func (g *Graph) Order() []string {
	out := make([]string, len(g.sigs))
	for i, s := range g.sigs {
		out[i] = s.ID
	}
	return out
}

// Lacks says whether the signal at place i reads nothing for want of others, of which missing says by their places
// in Order whether they have no reading, and names one that it wants.
func (g *Graph) Lacks(i int, missing func(at int) bool) (at int, lacks bool) {
	return g.sigs[i].Expr.Lacks(missing)
}

// Swing is the most that the draws of the signal at place i and of those that it reads move it from its value without them, in
// millionths.
func (g *Graph) Swing(i int) int64 { return g.sigs[i].swing }

// swing is that of n, each signal that it reads being in g.
func (g *Graph) swing(n *signal.Expr) int64 {
	if n.Fn == "" {
		if n.Ref == "" {
			return 0
		}
		return g.sigs[n.At].swing
	}
	var sum, most int64
	for _, a := range n.Args {
		s := g.swing(a)
		sum, most = sum+s, max(most, s)
	}
	switch n.Fn {
	case signal.Noise:
		return sum + n.Value
	case signal.On, signal.Past, signal.Most, signal.Least:
		return most
	case signal.Table:
		if most == 0 {
			return 0
		}
		steepest := 0.0
		for i, p := range n.Points[1:] {
			steepest = max(steepest, float64(p.Is-n.Points[i].Is)/float64(p.At-n.Points[i].At))
		}
		all := n.Points[len(n.Points)-1].Is - n.Points[0].Is
		return min(int64(min(steepest*float64(most), float64(all)))+pow10(6-n.Scale), all) // rounding may add a last decimal
	}
	return sum
}

// Gated lists, sorted, the signals whose value region decides: by an on of it, or through a signal they read.
func (g *Graph) Gated(region string) []string {
	gated := make([]bool, len(g.sigs))
	var out []string
	for i, s := range g.sigs {
		gated[i] = slices.Contains(s.Regions, region) || slices.ContainsFunc(s.Inputs, func(in int) bool { return gated[in] })
		if gated[i] {
			out = append(out, s.ID)
		}
	}
	slices.Sort(out)
	return out
}

// Moving lists, in order, the places in Order of the signals that can read other than they last did with nothing but the tick
// changed: those that draw or count, and those that read one.
func (g *Graph) Moving() []int { return slices.Clone(g.moving) }

// moves says whether n's own terms do: a draw is of its tick, and a count goes on at each.
func moves(n *signal.Expr) bool {
	return n.Fn == signal.Noise || n.Fn == signal.Counter || slices.ContainsFunc(n.Args, moves)
}

// Told is a value that is worked out outside the graph, in millionths. It is written in Scale decimals, or in those of the
// definition of its signal where these are more.
type Told struct {
	Value int64
	Scale int
}

// String is the value as it is written.
func (t Told) String() string { return format(t.Value, t.Scale) }

// Tell is v as the signal at place i is told it: in the decimals of its definition, and within what a number can be written in.
func (g *Graph) Tell(i int, v float64) Told {
	scale := g.sigs[i].Expr.Scale
	v = math.Round(float64(min(max(v, -mostTold/unit), mostTold/unit) * unit))
	return Told{Value: round(int64(v), scale), Scale: scale}
}

// Drawn is the place of the signal whose reading the one at place i gives with a draw of its own and nothing else.
func (g *Graph) Drawn(i int) (of int, ok bool) {
	e := g.sigs[i].Expr
	if g.sigs[i].Fixed != "" || e.Fn != signal.Noise || e.Args[0].Ref == "" {
		return 0, false
	}
	return e.Args[0].At, true
}

// Sampling is what Sample reads at one tick of one seed. Live, Held, Given, Told, Offset and Last are by place in Order.
type Sampling struct {
	Seed   uint64
	At     int64
	Live   []bool                   // which signals may be sampled
	On     func(region string) bool // which regions are on
	Past   func(limit string) bool  // which limits, each <signal>.<limit>, are passed; none where it is nil
	Held   map[int]string
	Given  map[int]string
	Told   map[int]*Told // of the signals that Of was told of
	Offset map[int]string
	Last   []string // the texts the signals last read, by which a count and a hysteresis go, from zero or anew without one
	// Again says that nothing but At, and Last at the places Moving lists, differs from what the Sampler last took, so that
	// only those signals need evaluating.
	Again bool
}

// Sampler samples a graph tick after tick. What it keeps from one to the next only saves work: it reads what a new one does.
type Sampler struct {
	g    *Graph
	vals []int64
	out  []string
	wide []bool // a count past the range of a number, which nothing reading it can take
	kept []written
}

// written is a value and the text it is written as.
type written struct {
	v     int64
	scale int
	text  string
}

// Sampler is a new sampler of g.
func (g *Graph) Sampler() *Sampler {
	n := len(g.sigs)
	return &Sampler{g: g, vals: make([]int64, n), out: make([]string, n), wide: make([]bool, n), kept: make([]written, n)}
}

// Sample evaluates, in order, every signal t.Live says may be sampled, as decimal text. The texts it returns are by place in
// Order, and the slice holds until the next Sample. A signal held reads its held text, a number as Number reads one, and every
// signal reading it reads that value. A signal of a plain number may be given another, which it reads in place of its own,
// written in the finer of their decimals; one that is told a value reads that, rounded to its decimals, and so does what reads
// it. A signal not held, that does not go on from what it last read, with an offset, a number as Shifts takes one, reads the
// model's value and the offset, written in the finer of their decimals. One fixed in exponent form reads its text, or held,
// its held text. A counter that last read what it cannot count from, or is held at it, reads that text as it is, and a whole
// count past the range of a number is written as it is; no signal can read either. A signal is left out, with no text, when it
// is not live, needs one left out or one no signal can read, or would be written, rounded to its decimals, past the range a
// number can be written in, which only a held or given value, or offsets on the signals it reads, can drive it to. No
// definition is long enough for a sum of values within that range to overflow.
func (s *Sampler) Sample(t Sampling) []string {
	if t.Again {
		for _, i := range s.g.moving {
			s.sample(i, t)
		}
		return s.out
	}
	for i := range s.g.sigs {
		s.sample(i, t)
	}
	return s.out
}

// sample evaluates the signal at place i, once every signal it reads is.
func (s *Sampler) sample(i int, t Sampling) {
	d := s.g.sigs[i]
	s.vals[i], s.out[i], s.wide[i] = 0, "", false
	if !t.Live[i] {
		return
	}
	if _, lacks := d.Expr.Lacks(s.missing); lacks {
		return
	}
	held, holds := t.Held[i]
	if d.Fixed != "" {
		if s.out[i] = d.Fixed; held != "" {
			s.out[i] = held
		}
		return
	}
	if holds {
		if n, ok := whole(held); ok && d.Counter() && d.Expr.Scale == 0 {
			s.out[i] = held
			s.vals[i], s.wide[i] = counted(n)
		} else if v, _, ok := signal.Number(held); ok {
			s.vals[i], s.out[i] = v, held
		} else { // of a count, as a start holds it: Takes refuses such a hold
			s.out[i], s.wide[i] = held, true
		}
		return
	}
	e := evaluation{vals: s.vals, missing: s.missing, seed: t.Seed, id: d.ID, tick: t.At, on: t.On, past: t.Past}
	scale := d.Expr.Scale
	if d.Counter() && i < len(t.Last) {
		last := t.Last[i]
		if n, ok := whole(last); d.Expr.Scale == 0 && (ok || last == "") {
			// Rounded as any value is written, half away from zero: a held input may be finer than the rate.
			rate := (max(eval(d.Expr.Args[0], e), 0) + unit/2) / unit
			n = min(n, math.MaxInt64-rate) + rate
			s.out[i] = strconv.FormatInt(n, 10)
			s.vals[i], s.wide[i] = counted(n)
			return
		}
		if last != "" {
			n, fine, ok := signal.Number(last)
			if !ok {
				// What it cannot count from it reads as it is, as the controller showed it: counting from zero would
				// show a count that fell, and leaving it out an unreadable count the controller never showed.
				s.out[i], s.wide[i] = last, true
				return
			}
			// Written in its rate's decimals alone, a count read in finer ones would fall.
			e.was, scale = max(n, 0), max(scale, fine)
		}
	}
	if d.Expr.Fn == signal.Hysteresis && i < len(t.Last) {
		e.was, _, e.had = signal.Number(t.Last[i])
	}
	e.scale = scale
	v := eval(d.Expr, e)
	if text, ok := t.Given[i]; ok {
		if n, fine, ok := signal.Number(text); ok {
			v, scale = n, max(scale, fine)
		}
	}
	if told := t.Told[i]; told != nil {
		scale = max(scale, told.Scale)
		v = round(min(max(told.Value, -mostTold), mostTold), scale)
	}
	if text, ok := t.Offset[i]; ok && !d.Recalls() {
		if n, fine, ok := signal.Number(text); ok {
			v, scale = v+n, max(scale, fine)
		}
	}
	if abs(round(v, scale)) <= maxValue {
		s.vals[i], s.out[i] = v, s.text(i, v, scale)
	}
}

// missing says whether the signal at place i has no reading that another can take.
func (s *Sampler) missing(i int) bool { return s.out[i] == "" || s.wide[i] }

// text is v written in scale decimals, for the signal at place i.
func (s *Sampler) text(i int, v int64, scale int) string {
	k := &s.kept[i]
	if k.text == "" || k.v != v || k.scale != scale {
		*k = written{v, scale, format(v, scale)}
	}
	return k.text
}

// Wrote is the value, in millionths, of text where that is what the signal at place i was last written as from a value; false for
// any other text.
func (s *Sampler) Wrote(i int, text string) (int64, bool) {
	k := &s.kept[i]
	if text == "" || k.text != text {
		return 0, false
	}
	return round(k.v, k.scale), true
}

type evaluation struct {
	vals    []int64
	missing func(i int) bool // whether the signal at place i has none of vals
	seed    uint64
	id      string
	tick    int64
	on      func(region string) bool
	past    func(limit string) bool
	was     int64 // what a counter or a hysteresis last read
	had     bool  // whether a hysteresis read anything
	// scale is the decimals a counter is written in: its rate's, or what it last read's where those are finer.
	scale int
}

func eval(n *signal.Expr, e evaluation) int64 {
	switch n.Fn {
	case "":
		if n.Ref != "" {
			return e.vals[n.At]
		}
		return n.Value
	case signal.Sum:
		var v int64
		for _, a := range n.Args {
			v += eval(a, e)
		}
		return v
	case signal.Most:
		v := eval(n.Args[0], e)
		for _, a := range n.Args[1:] {
			v = max(v, eval(a, e))
		}
		return v
	case signal.Least:
		v := int64(math.MaxInt64)
		for _, a := range n.Args {
			if _, lacks := a.Lacks(e.missing); !lacks {
				v = min(v, eval(a, e))
			}
		}
		return v
	case signal.Table:
		if _, lacks := n.Args[0].Lacks(e.missing); lacks {
			return n.Points[len(n.Points)-1].Is
		}
		return round(along(n.Points, eval(n.Args[0], e)), n.Scale)
	case signal.Hysteresis:
		if v := eval(n.Args[0], e); !e.had || v > e.was || v < e.was-n.Value {
			return v
		}
		return e.was
	case signal.On:
		if e.on(n.Ref) {
			return eval(n.Args[0], e)
		}
		return eval(n.Args[1], e)
	case signal.Past:
		if e.past != nil && e.past(n.Ref) {
			return eval(n.Args[0], e)
		}
		return eval(n.Args[1], e)
	case signal.Counter:
		top := maxValue - maxValue%pow10(6-max(n.Scale, e.scale))
		return min(e.was+max(eval(n.Args[0], e), 0), max(top, e.was))
	}
	return noised(eval(n.Args[0], e), n.Value, n.Scale, e.seed, e.id, e.tick)
}

// along is the value at x of the lines from each of points to the next, and outside of them that of the nearest.
func along(points []signal.Point, x int64) int64 {
	next := slices.IndexFunc(points, func(p signal.Point) bool { return x < p.At })
	switch next {
	case -1:
		return points[len(points)-1].Is
	case 0:
		return points[0].Is
	}
	from, to := points[next-1], points[next]
	// The product may be wider than 64 bits, which the quotient, at most up, is not.
	up, past, wide := uint64(to.Is-from.Is), uint64(x-from.At), uint64(to.At-from.At) //nolint:gosec // none is below 0
	high, low := bits.Mul64(up, past)
	part, _ := bits.Div64(high, low, wide)
	return from.Is + int64(part) //nolint:gosec // at most to.Is
}

// noised is x plus quantity's draw at tick under seed, in [-a, a] in steps of the scale's last decimal.
func noised(x, a int64, scale int, seed uint64, quantity string, tick int64) int64 {
	step := pow10(6 - scale)
	span := a / step
	k := int64(draw(seed, quantity, tick)%uint64(2*span+1)) - span //nolint:gosec // span is at most maxValue: no overflow
	return x + k*step
}

// Takes says whether id, a signal of the graph, can be held at text: a number, or for a count of a whole rate, a whole
// number to 2^63-1. A count is never held at digits led by a zero, which no count is written with. Only a signal fixed in
// exponent form is held at a number in that form, as one that others read would leave them nothing to read.
func (g *Graph) Takes(id, text string) bool {
	s, ok := g.of(id)
	if !ok || s.Counter() && zeroLed(text) {
		return false
	}
	if s.Counter() && s.Expr.Scale == 0 {
		if _, ok := whole(text); ok {
			return true
		}
	}
	if f, exp := signal.Fixed(text); s.Fixed != "" && exp {
		return f == text
	}
	_, _, number := signal.Number(text)
	return number
}

// Shifts says whether id can be offset by text: a number with no zero leading its whole digits and no sign on a zero, of a
// signal that does not go on from what it last read and is not fixed in exponent form, that cannot drive the signal past the
// range a number can be written in, from the value given it where given is not empty, as Sample reads it, and else from its
// own. Offsets on the signals it reads may still drive a reader past it.
func (g *Graph) Shifts(id, text, given string) bool {
	s, ok := g.of(id)
	n, _, number := signal.Number(text)
	if !ok || s.Recalls() || s.Fixed != "" || !number || zeroLed(text) || n == 0 && text[0] == '-' {
		return false
	}
	from := s.Bound
	if given != "" {
		v, _, ok := signal.Number(given)
		if !ok {
			return false
		}
		from = abs(v)
	}
	return from+abs(n) <= maxValue
}

// zeroLed says whether text's whole digits are led by a zero that is not their only one.
func zeroLed(text string) bool {
	d := strings.TrimPrefix(text, "-")
	return len(d) > 1 && d[0] == '0' && d[1] != '.'
}

// counted is a whole count as a value, in millionths, or whether it is wider than a value can be.
func counted(n int64) (int64, bool) {
	if n > maxValue/unit {
		return 0, true
	}
	return n * unit, false
}

// whole is text read as a count: decimal digits alone, at most 2^63-1.
func whole(text string) (int64, bool) {
	if text == "" || strings.Trim(text, "0123456789") != "" || zeroLed(text) {
		return 0, false
	}
	n, err := strconv.ParseInt(text, 10, 64)
	return n, err == nil
}

// draw is a function of its arguments alone, so a reading does not depend on how often or in what order it was
// read.
func draw(seed uint64, quantity string, tick int64) uint64 {
	h := fnv.New64a()
	h.Write(strconv.AppendInt([]byte(quantity+"@"), tick, 10))
	return mix(mix(seed) ^ h.Sum64())
}

// mix is the SplitMix64 finalizer.
func mix(z uint64) uint64 {
	z += 0x9e3779b97f4a7c15
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// format writes v as a BMC prints a reading: rounded half away from zero to scale decimals, and with no sign when every
// digit printed is zero.
func format(v int64, scale int) string {
	neg := v < 0
	v = abs(round(v, scale)) / pow10(6-scale)
	var buf [32]byte
	b := buf[:0]
	if neg && v != 0 {
		b = append(b, '-')
	}
	b = strconv.AppendInt(b, v/pow10(scale), 10)
	if scale > 0 {
		// A leading 1 keeps the fraction's leading zeros, and is dropped.
		var fb [24]byte
		frac := strconv.AppendInt(fb[:0], pow10(scale)+v%pow10(scale), 10)
		b = append(append(b, '.'), frac[1:]...)
	}
	return string(b)
}

// round is v rounded half away from zero to scale decimals, still in millionths.
func round(v int64, scale int) int64 {
	step := pow10(6 - scale)
	if v < 0 {
		return -((-v + step/2) / step * step)
	}
	return (v + step/2) / step * step
}

func pow10(n int) int64 {
	p := int64(1)
	for range n {
		p *= 10
	}
	return p
}

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
