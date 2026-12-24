// SPDX-License-Identifier: BSD-3-Clause

package signal

import (
	"container/heap"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ErrDefinition is the error Compile returns; it never quotes the definition it refused.
var ErrDefinition = errors.New("signal: a definition is not one the graph can evaluate")

// ErrExponent is the ErrDefinition of a number in exponent form where none can be.
var ErrExponent = fmt.Errorf("%w: a number in exponent form is a whole definition, within its bounds, that no signal reads",
	ErrDefinition)

// A definition is one expression:
//
//	def    = expr | "counter" "(" expr ")" | fixed
//	expr   = number | name | call | on
//	call   = ("sum" | "noise") "(" expr { "," expr } ")"
//	on     = "on" "(" region "," expr "," expr ")"
//	number = ["-"] 1-9 digits ["." 1-6 digits]
//	name   = a signal id
//	region = a region's key, such as host.power
//	fixed  = ["-"] digit but 0 ["." 1-16 digits] ("e" | "E") ["+" | "-"] 1-3 digits
//
// sum adds its arguments. noise(x, a) is x plus a draw in [-a, a], in steps of the finest decimal x or a is
// written with; a is a number, and a signal has at most one draw a tick. on is its first value while the region
// is on and its second while it is not; it counts as a call of three arguments. A value keeps the most decimals
// of what it is made from.
//
// counter is a count: at each tick it adds its rate, where that is above zero, to what it last read, from zero where it
// read nothing, and it stops at the most it can write. A count of a whole rate that last read a whole number is held
// to 2^63-1, as wide as the byte and energy counts a part keeps; any other stays in the range of a number. It is a
// whole definition, never a term of one, so nothing noises it; and since a count may reach the top of its range, a sum
// over one is refused, and a signal reading a count wider than a number reads nothing.
//
// fixed is a value past what millionths hold, such as a very small error rate: the signal reads the definition's text as
// it is written, at every tick. The text is never worked out as a value, so no signal may read it and nothing offsets
// it. Its mantissa has the 17 digits that tell any two float64 apart, its exponent is at most MaxExponent from zero, and
// a zero exponent has no minus, as nothing writes one.
const (
	maxDefinition = 256
	maxDepth      = 8
	maxArgs       = 8
	unit          = 1_000_000           // values are held in millionths
	maxValue      = 999_999_999_999_999 // the largest a number can be written, in millionths
)

var name = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*(\.[A-Za-z0-9_-]+)*$`)

// MaxExponent is the furthest from zero the exponent of a signal fixed in exponent form can be: past what a float64 holds,
// and short enough to write out as a plain decimal.
const MaxExponent = 400

var (
	exponent    = regexp.MustCompile(`^-?[1-9](?:\.[0-9]{1,16})?[eE]([+-]?[0-9]{1,3})$`)
	exponential = regexp.MustCompile(`^-?[0-9]+(?:\.[0-9]+)?[eE]`) // a number with an exponent, whatever its bounds
)

// Fixed is the text a signal defined as def always reads, and whether def is one fixed in exponent form.
func Fixed(def string) (string, bool) {
	text := strings.Trim(def, " \t")
	m := exponent.FindStringSubmatch(text)
	if m == nil {
		return "", false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < -MaxExponent || n > MaxExponent || n == 0 && m[1][0] == '-' {
		return "", false
	}
	return text, true
}

// Graph is one node's signals, compiled. It is never changed once compiled.
type Graph struct {
	order   []string
	sigs    map[string]*sig
	ordered []*sig // by place in order
	moving  []int  // the places of those that move
	regions []string
	bounds  map[string]int64 // the most each signal's value can be from zero, as its definition gives it
}

type sig struct {
	expr    *node
	inputs  []string
	at      []int // the places of inputs in order
	scale   int
	counter bool
	fixed   string // the text of a signal fixed in exponent form, which has no value
	moves   bool   // whether it can read other than it last did with nothing but the tick changed
}

type node struct {
	fn    string // "" for a number or a name
	ref   string // a signal, or on's region
	at    int    // a signal's place in order
	val   int64  // a number, or noise's amplitude, in millionths
	scale int
	args  []*node
}

// Compile compiles each signal's definition, keyed by signal id. It refuses an id that is not a plain dotted
// name, a definition that is not one, a name of no signal, a cycle, a signal reading one fixed in exponent form, and a
// value that could leave the range a number can be written in.
func Compile(defs map[string]string) (*Graph, error) {
	g := &Graph{sigs: make(map[string]*sig, len(defs))}
	regions := map[string]struct{}{}
	// In order, so that of two refusals the same is given every run.
	for _, id := range slices.Sorted(maps.Keys(defs)) {
		def := defs[id]
		if !name.MatchString(id) {
			return nil, fmt.Errorf("%w: an id that is not a plain name", ErrDefinition)
		}
		p := parser{src: def}
		e, err := p.parse()
		if err != nil {
			return nil, err
		}
		g.sigs[id] = &sig{expr: e, inputs: slices.Sorted(maps.Keys(p.refs)), counter: e.fn == "counter", fixed: p.fixed}
		maps.Copy(regions, p.regions)
	}
	g.regions = slices.Sorted(maps.Keys(regions))
	if err := g.sort(); err != nil {
		return nil, err
	}
	place := make(map[string]int, len(g.order))
	for i, id := range g.order {
		place[id] = i
	}
	bound := make(map[string]int64, len(g.sigs))
	g.bounds = bound
	for _, id := range g.order {
		s := g.sigs[id]
		g.ordered = append(g.ordered, s)
		for _, in := range s.inputs {
			if g.sigs[in].fixed != "" {
				return nil, ErrExponent
			}
			s.at = append(s.at, place[in])
		}
		s.expr.resolve(place)
		b := s.expr.bound(bound)
		if b > maxValue {
			return nil, fmt.Errorf("%w: a value out of range", ErrDefinition)
		}
		bound[id] = b
		s.scale = s.expr.decimals(g)
		s.moves = s.expr.moves() || slices.ContainsFunc(s.at, func(in int) bool { return g.ordered[in].moves })
		if s.moves {
			g.moving = append(g.moving, len(g.ordered)-1)
		}
	}
	return g, nil
}

// sort puts each signal after its inputs, taking the least id ready at each step. A signal that reads one no
// definition gives is never ready, like one in a cycle.
func (g *Graph) sort() error {
	waiting := make(map[string]int, len(g.sigs))
	readers := map[string][]string{}
	ready := &ids{}
	for id, s := range g.sigs {
		waiting[id] = len(s.inputs)
		for _, in := range s.inputs {
			readers[in] = append(readers[in], id)
		}
		if len(s.inputs) == 0 {
			heap.Push(ready, id)
		}
	}
	for ready.Len() > 0 {
		id := heap.Pop(ready).(string)
		g.order = append(g.order, id)
		for _, r := range readers[id] {
			if waiting[r]--; waiting[r] == 0 {
				heap.Push(ready, r)
			}
		}
	}
	if len(g.order) != len(g.sigs) {
		return fmt.Errorf("%w: a cycle or a name of no signal", ErrDefinition)
	}
	return nil
}

type ids []string

func (h ids) Len() int           { return len(h) }
func (h ids) Less(i, j int) bool { return h[i] < h[j] }
func (h ids) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *ids) Push(x any)        { *h = append(*h, x.(string)) }
func (h *ids) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

// Zero is the text a counter resets to, and whether id is a counter.
func (g *Graph) Zero(id string) (string, bool) {
	s, ok := g.sigs[id]
	if !ok || !s.counter {
		return "", false
	}
	return format(0, s.scale), true
}

// Regions lists, sorted, every region an on term names.
func (g *Graph) Regions() []string { return slices.Clone(g.regions) }

// Order lists every signal, each after the signals it reads; ties go by id.
func (g *Graph) Order() []string { return slices.Clone(g.order) }

// Inputs lists, sorted, the signals id reads.
func (g *Graph) Inputs(id string) []string {
	if s, ok := g.sigs[id]; ok {
		return slices.Clone(s.inputs)
	}
	return nil
}

// Gated lists, sorted, the signals whose value region decides: by an on of it, or through a signal they read.
func (g *Graph) Gated(region string) []string {
	gated := map[string]bool{}
	var out []string
	for _, id := range g.order {
		s := g.sigs[id]
		gated[id] = s.expr.reads(region) || slices.ContainsFunc(s.inputs, func(in string) bool { return gated[in] })
		if gated[id] {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// Moving lists, in order, the places in Order of the signals that can read other than they last did with nothing but the tick
// changed: those that draw or count, and those that read one.
func (g *Graph) Moving() []int { return slices.Clone(g.moving) }

// moves says whether n's own terms do: a draw is of its tick, and a count goes on at each.
func (n *node) moves() bool {
	return n.fn == "noise" || n.fn == "counter" || slices.ContainsFunc(n.args, (*node).moves)
}

func (n *node) resolve(place map[string]int) {
	if n.fn == "" && n.ref != "" {
		n.at = place[n.ref]
	}
	for _, a := range n.args {
		a.resolve(place)
	}
}

func (n *node) reads(region string) bool {
	return n.fn == "on" && n.ref == region || slices.ContainsFunc(n.args, func(a *node) bool { return a.reads(region) })
}

// Sampling is what Sample reads at one tick of one seed. Live, Held, Given, Offset and Last are by place in Order.
type Sampling struct {
	Seed   uint64
	At     int64
	Live   []bool                   // which signals may be sampled
	On     func(region string) bool // which regions are on
	Held   map[int]string
	Given  map[int]string
	Offset map[int]string
	Last   []string // the texts the signals last read, which a counter counts on from, or from zero where it read nothing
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
	n := len(g.order)
	return &Sampler{g: g, vals: make([]int64, n), out: make([]string, n), wide: make([]bool, n), kept: make([]written, n)}
}

// Sample evaluates, in order, every signal t.Live says may be sampled, as decimal text. The texts it returns are by
// place in Order, and the slice holds until the next Sample. A signal held reads its held text, a number as Number
// reads one, and every signal reading it reads that value. A signal of a plain number may be given another, which it
// reads in place of its own, written in the finer of their decimals. A signal not held, and no counter, with an offset,
// a number as Shifts takes one, reads the model's value and the offset, written in the finer of their decimals. One
// fixed in exponent form reads its text, or held, its held text. A counter that last read what it cannot count from
// reads that text again, and a whole count past the range of a number is written as it is; no signal can read either. A
// signal is left out, with no text, when it is not live, reads one left out or one no signal can read, or would be
// written, rounded to its decimals, past the range a number can be written in, which only a held or given value, or
// offsets on the signals it reads, can drive it to. No definition is long enough for a sum of values within that range
// to overflow.
func (s *Sampler) Sample(t Sampling) []string {
	if t.Again {
		for _, i := range s.g.moving {
			s.sample(i, t)
		}
		return s.out
	}
	for i := range s.g.ordered {
		s.sample(i, t)
	}
	return s.out
}

// sample evaluates the signal at place i, once every signal it reads is.
func (s *Sampler) sample(i int, t Sampling) {
	d := s.g.ordered[i]
	s.vals[i], s.out[i], s.wide[i] = 0, "", false
	if !t.Live[i] || slices.ContainsFunc(d.at, func(in int) bool { return s.out[in] == "" || s.wide[in] }) {
		return
	}
	held, holds := t.Held[i]
	if d.fixed != "" {
		if s.out[i] = d.fixed; held != "" {
			s.out[i] = held
		}
		return
	}
	if holds {
		if n, ok := whole(held); ok && d.counter && d.scale == 0 {
			s.out[i] = held
			s.vals[i], s.wide[i] = counted(n)
		} else if n, err := literal(held); err == nil {
			s.vals[i], s.out[i] = n.val, held
		}
		return
	}
	e := evaluation{vals: s.vals, seed: t.Seed, id: s.g.order[i], tick: t.At, on: t.On}
	scale := d.scale
	if d.counter && i < len(t.Last) {
		last := t.Last[i]
		if n, ok := whole(last); d.scale == 0 && (ok || last == "") {
			// Rounded as any value is written, half away from zero: a held input may be finer than the rate.
			rate := (max(d.expr.args[0].eval(e), 0) + unit/2) / unit
			n = min(n, math.MaxInt64-rate) + rate
			s.out[i] = strconv.FormatInt(n, 10)
			s.vals[i], s.wide[i] = counted(n)
			return
		}
		if last != "" {
			n, err := literal(last)
			if err != nil {
				// What it cannot count from it reads as it is, as the controller showed it: counting from zero would
				// show a count that fell, and leaving it out an unreadable count the controller never showed.
				s.out[i], s.wide[i] = last, true
				return
			}
			// Written in its rate's decimals alone, a count read in finer ones would fall.
			e.was, scale = max(n.val, 0), max(scale, n.scale)
		}
	}
	e.scale = scale
	v := d.expr.eval(e)
	if text, ok := t.Given[i]; ok {
		if n, err := literal(text); err == nil {
			v, scale = n.val, max(scale, n.scale)
		}
	}
	if text, ok := t.Offset[i]; ok && !d.counter {
		if n, err := literal(text); err == nil {
			v, scale = v+n.val, max(scale, n.scale)
		}
	}
	if abs(round(v, scale)) <= maxValue {
		s.vals[i], s.out[i] = v, s.text(i, v, scale)
	}
}

// text is v written in scale decimals, for the signal at place i.
func (s *Sampler) text(i int, v int64, scale int) string {
	k := &s.kept[i]
	if k.text == "" || k.v != v || k.scale != scale {
		*k = written{v, scale, format(v, scale)}
	}
	return k.text
}

type evaluation struct {
	vals []int64
	seed uint64
	id   string
	tick int64
	on   func(region string) bool
	was  int64 // what a counter last read
	// scale is the decimals a counter is written in: its rate's, or what it last read's where those are finer.
	scale int
}

func (n *node) eval(e evaluation) int64 {
	switch n.fn {
	case "":
		if n.ref != "" {
			return e.vals[n.at]
		}
		return n.val
	case "sum":
		var v int64
		for _, a := range n.args {
			v += a.eval(e)
		}
		return v
	case "on":
		if e.on(n.ref) {
			return n.args[0].eval(e)
		}
		return n.args[1].eval(e)
	case "counter":
		top := maxValue - maxValue%pow10(6-max(n.scale, e.scale))
		return min(e.was+max(n.args[0].eval(e), 0), max(top, e.was))
	}
	return noised(n.args[0].eval(e), n.val, n.scale, e.seed, e.id, e.tick)
}

// noised is x plus quantity's draw at tick under seed, in [-a, a] in steps of the scale's last decimal.
func noised(x, a int64, scale int, seed uint64, quantity string, tick int64) int64 {
	step := pow10(6 - scale)
	span := a / step
	k := int64(draw(seed, quantity, tick)%uint64(2*span+1)) - span //nolint:gosec // span is at most maxValue: no overflow
	return x + k*step
}

// bound is the most n's value can be from zero, given each signal's.
func (n *node) bound(sigs map[string]int64) int64 {
	switch n.fn {
	case "":
		if n.ref != "" {
			return sigs[n.ref]
		}
		return abs(n.val)
	case "noise":
		return min(n.args[0].bound(sigs)+n.val, maxValue+1)
	case "on":
		return max(n.args[0].bound(sigs), n.args[1].bound(sigs))
	case "counter":
		if n.args[0].bound(sigs) > maxValue {
			return maxValue + 1
		}
		return maxValue
	}
	var b int64
	for _, a := range n.args {
		b = min(b+a.bound(sigs), maxValue+1)
	}
	return b
}

func (n *node) decimals(g *Graph) int {
	if n.ref != "" && n.fn == "" {
		return g.sigs[n.ref].scale
	}
	d := n.scale
	for _, a := range n.args {
		d = max(d, a.decimals(g))
	}
	n.scale = d
	return d
}

// Takes says whether id, a signal of the graph, can be held at text: a number, or for a count of a whole rate, a whole
// number to 2^63-1. A count is never held at digits led by a zero, which no count is written with. Only a signal fixed in
// exponent form is held at a number in that form, as one that others read would leave them nothing to read.
func (g *Graph) Takes(id, text string) bool {
	s, ok := g.sigs[id]
	if !ok || s.counter && zeroLed(text) {
		return false
	}
	if s.counter && s.scale == 0 {
		if _, ok := whole(text); ok {
			return true
		}
	}
	if f, exp := Fixed(text); s.fixed != "" && exp {
		return f == text
	}
	_, err := literal(text)
	return err == nil
}

// Shifts says whether id can be offset by text: a number with no zero leading its whole digits and no sign on a zero, of
// a signal that is no counter and not fixed in exponent form, that cannot drive the signal past the range a number can be
// written in, from the value given it where given is not empty, as Sample reads it, and else from its own. Offsets on the
// signals it reads may still drive a reader past it.
func (g *Graph) Shifts(id, text, given string) bool {
	s, ok := g.sigs[id]
	n, err := literal(text)
	if !ok || s.counter || s.fixed != "" || err != nil || zeroLed(text) || n.val == 0 && text[0] == '-' {
		return false
	}
	from := g.bounds[id]
	if given != "" {
		v, err := literal(given)
		if err != nil {
			return false
		}
		from = abs(v.val)
	}
	return from+abs(n.val) <= maxValue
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

func literal(text string) (*node, error) {
	p := parser{src: text}
	if text == "" {
		return nil, refuse("a number that is not one")
	}
	n, err := p.number()
	if err != nil || p.pos != len(text) {
		return nil, refuse("a number that is not one")
	}
	return n, nil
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

type parser struct {
	src     string
	pos     int
	refs    map[string]struct{}
	regions map[string]struct{}
	noises  int
	fixed   string
}

func refuse(why string) error { return fmt.Errorf("%w: %s", ErrDefinition, why) }

func (p *parser) parse() (*node, error) {
	if len(p.src) > maxDefinition {
		return nil, refuse("a definition too long")
	}
	p.refs, p.regions = map[string]struct{}{}, map[string]struct{}{}
	if text, ok := Fixed(p.src); ok {
		p.fixed = text
		return &node{}, nil
	}
	n, err := p.expr(0)
	if err != nil {
		return nil, err
	}
	if p.space(); p.pos != len(p.src) {
		return nil, refuse("text after the expression")
	}
	return n, nil
}

func (p *parser) space() {
	for p.pos < len(p.src) && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t') {
		p.pos++
	}
}

func (p *parser) expr(depth int) (*node, error) {
	p.space()
	if p.pos == len(p.src) {
		return nil, refuse("an expression missing")
	}
	if c := p.src[p.pos]; c == '-' || c >= '0' && c <= '9' {
		if exponential.MatchString(p.src[p.pos:]) {
			return nil, ErrExponent
		}
		return p.number()
	}
	word, err := p.name()
	if err != nil {
		return nil, err
	}
	if p.space(); p.pos == len(p.src) || p.src[p.pos] != '(' {
		p.refs[word] = struct{}{}
		return &node{ref: word}, nil
	}
	if word != "sum" && word != "noise" && word != "on" && word != "counter" {
		return nil, refuse("an unknown function")
	}
	if word == "counter" && depth > 0 {
		return nil, refuse("a counter within a definition")
	}
	if depth == maxDepth {
		return nil, refuse("calls nested too deep")
	}
	p.pos++
	n := &node{fn: word}
	if word == "on" {
		if err := p.region(n); err != nil {
			return nil, err
		}
	}
	for {
		a, err := p.expr(depth + 1)
		if err != nil {
			return nil, err
		}
		if n.args = append(n.args, a); len(n.args) > maxArgs {
			return nil, refuse("too many arguments")
		}
		p.space()
		if p.pos == len(p.src) {
			return nil, refuse("a call not closed")
		}
		if c := p.src[p.pos]; c == ')' {
			p.pos++
			break
		} else if c != ',' {
			return nil, refuse("a call not closed")
		}
		p.pos++
	}
	switch {
	case word == "noise":
		return n, p.noise(n)
	case word == "on" && len(n.args) != 2:
		return nil, refuse("on takes a region and two values")
	case word == "counter" && len(n.args) != 1:
		return nil, refuse("counter takes one rate")
	}
	return n, nil
}

func (p *parser) name() (string, error) {
	p.space()
	start := p.pos
	for p.pos < len(p.src) && (strings.IndexByte(".-_", p.src[p.pos]) >= 0 || alnum(p.src[p.pos])) {
		p.pos++
	}
	if word := p.src[start:p.pos]; name.MatchString(word) {
		return word, nil
	}
	return "", refuse("a name that is not one")
}

func (p *parser) region(n *node) error {
	r, err := p.name()
	if err != nil {
		return err
	}
	if p.space(); p.pos == len(p.src) || p.src[p.pos] != ',' {
		return refuse("on takes a region and two values")
	}
	p.pos++
	n.ref, p.regions[r] = r, struct{}{}
	return nil
}

func (p *parser) noise(n *node) error {
	if p.noises++; p.noises > 1 {
		return refuse("more than one draw")
	}
	if len(n.args) != 2 {
		return refuse("noise takes two arguments")
	}
	a := n.args[1]
	if a.fn != "" || a.ref != "" || a.val < 0 {
		return refuse("a noise amplitude that is not a number of zero or more")
	}
	n.val, n.scale, n.args = a.val, a.scale, n.args[:1]
	return nil
}

func (p *parser) number() (*node, error) {
	neg := p.src[p.pos] == '-'
	if neg {
		p.pos++
	}
	whole, ok := p.digits(9)
	if !ok {
		return nil, refuse("a number that is not one")
	}
	var frac int64
	scale := 0
	if p.pos < len(p.src) && p.src[p.pos] == '.' {
		p.pos++
		start := p.pos
		if frac, ok = p.digits(6); !ok {
			return nil, refuse("a number that is not one")
		}
		scale = p.pos - start
	}
	v := whole*unit + frac*pow10(6-scale)
	if neg {
		v = -v
	}
	return &node{val: v, scale: scale}, nil
}

func (p *parser) digits(most int) (int64, bool) {
	var v int64
	start := p.pos
	for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
		if p.pos-start == most {
			return 0, false
		}
		v = v*10 + int64(p.src[p.pos]-'0')
		p.pos++
	}
	return v, p.pos > start
}

func alnum(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
