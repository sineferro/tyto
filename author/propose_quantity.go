// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/platform/answerer"
)

// resources are the capture's answers as the generator reads them.
func (p *proposer) resources() []generate.Resource {
	if p.rs == nil {
		p.rs = p.o.resources()
	}
	return p.rs
}

// measure is a measure of the capture a row is proposed for: its gap and the set that binds it, and the hardware file of the
// set's tree, which holds the signals.
type measure struct {
	g       Gap
	q       *generate.Quantity
	set, hw string
}

func (p *proposer) quantity(g Gap) {
	// Where the run lists a capture that no set names, the set it goes in binds its measures.
	if len(p.o.sets.names) == 0 && p.listedAs == nil {
		p.noSetNames(g)
		return
	}
	q := p.quantityOf(g.Pointer)
	if q == nil {
		p.judge(g.fragment(g.File, ""), "the place holds characters a proposal does not print: bind it by hand")
		return
	}
	if len(p.o.sets.names) == 0 {
		var bound bool
		if g.File, bound = p.listedIn(q.ID()); bound {
			return
		}
	}
	m, ok := p.measureOf(g, q)
	if !ok || p.rowProposed(m) {
		return
	}
	shares := "the set of another level of the controller binds the place to the signal, which this row shares"
	shared, why := p.shared(m.set, m.hw, q.ID())
	if own, beside, held, at := p.besideOf(m.set, m.hw, q.ID()); at != "" {
		shared, why, shares = held, beside, "a set of another bundle that selects "+m.set+" binds the place to the "+
			"signal, which this row shares in the set that lists the capture"
		m.set = own
		if p.rowProposed(m) {
			return
		}
	}
	switch {
	case why != "":
		p.withheld(m.set, g.fragment("", ""), why)
	case shared != "":
		p.sharedRow(m, shared, shares)
	default:
		p.ownSignal(m)
	}
}

// noSetNames judges the measures of a capture no set names, which has no tree to bind them in: once, all of them.
func (p *proposer) noSetNames(g Gap) {
	if p.measures > 0 {
		g.Count = p.measures
		p.judge(g.fragment("", ""), "no set names the capture, so no tree binds its measures: list it in a set, as its "+
			"untagged proposal says, then propose again")
		p.measures = 0
	}
}

// quantityOf is the capture's measure at id, nil for none, as the generator tables them, read once.
func (p *proposer) quantityOf(id string) *generate.Quantity {
	if p.qs == nil {
		table := generate.Aliases(p.resources(), p.o.rules().Aliases)
		p.qs = map[string]*generate.Quantity{}
		for i := range table.Quantities {
			p.qs[table.Quantities[i].ID()] = &table.Quantities[i]
		}
	}
	return p.qs[id]
}

// measureOf is the measure q with the set that binds it, which the gap names as measureSet gives it, of the tree it is a gap
// of. Where that is no set a row can go in, it judges the measure and says false.
func (p *proposer) measureOf(g Gap, q *generate.Quantity) (measure, bool) {
	set := g.File
	if !strings.HasSuffix(set, ".yaml") {
		p.judge(g.fragment(set, ""), "the relay's level is no id a set can be named by: bind it in the set of its level by hand")
		return measure{}, false
	}
	hw := treeOfFile(set) + "/hardware.yaml"
	if p.now(set) == nil || p.now(hw) == nil {
		p.judge(g.fragment(set, "/stated"), "the tree has no set of the controller, or no hardware file, to bind it in")
		return measure{}, false
	}
	return measure{g, q, set, hw}, true
}

// rowProposed says whether another capture of the run proposes the row of the measure in its set, which is then counted as
// withheld.
func (p *proposer) rowProposed(m measure) bool {
	if p.run().rows[m.set+"\x00"+m.q.ID()] {
		p.withheld(m.set, m.g.fragment("", ""), "another capture of the run proposes its row: apply that, and the gap closes")
		return true
	}
	return false
}

// sharedRow proposes the row that binds the measure of m to the signal another set binds the place to.
func (p *proposer) sharedRow(m measure, signal, shares string) {
	if why := p.rowFits(m.set, m.q.ID()); why != "" {
		p.withheld(m.set, m.g.fragment("", ""), why)
		return
	}
	row := m.g.fragment(m.set, "/stated")
	row.Value = List{Map{{"at", m.q.ID()}, {"source", "q:" + signal}, {"form", "as-captured"}}}
	row.Judgements = []string{shares}
	if p.putAll(row) {
		p.run().rows[m.set+"\x00"+m.q.ID()] = true
	}
}

// ownSignal proposes a signal of its own for the measure of m, with the row that binds it, and the chassis the signals hang
// on where the hardware file has none.
func (p *proposer) ownSignal(m measure) {
	rows := counterRows(p.now(m.hw))
	counter := m.q.Kind == generate.Counter
	id, free := signalName(m.q.ID(), func(id string) bool {
		if p.signalHeld(m.hw, id) {
			return true
		}
		_, held := heldBy(rows, id)
		return !counter && held
	})
	if !free {
		first, _ := signalName(m.q.ID(), func(string) bool { return false })
		p.judge(m.g.fragment(m.hw, "/signals/"+escaped(first)), "a row of the counter table takes every name the gauge "+
			"could have: narrow its pattern, or name the signal by hand")
		return
	}
	sig := m.g.fragment(m.hw, "/signals/"+escaped(id))
	if counter {
		sig.Value = Map{{"from", "counter(0)"}}
		sig.Judgements = []string{"one capture shows no rate: give the counter the rate it counts at"}
		if _, held := heldBy(rows, id); !held {
			sig.Judgements = append(sig.Judgements,
				"no row of the counter table holds it, so it never resets: add it to the row of what resets it")
		}
	} else {
		value, why := readingOf(p.resources(), *m.q)
		if value == "" {
			p.judge(sig, why)
			return
		}
		sig.Value = Map{{"from", value}}
	}
	if why := p.rowFits(m.set, m.q.ID()); why != "" {
		p.withheld(m.set, sig, why)
		return
	}
	row := m.g.fragment(m.set, "/stated")
	row.Value = List{Map{{"at", m.q.ID()}, {"source", "q:" + id}, {"form", "as-captured"}}}
	both := []Fragment{sig, row}
	chassis := !p.run().chassis[m.hw] && nodeAt(p.now(m.hw), "/components/chassis") == nil
	if chassis {
		hang := m.g.fragment(m.hw, "/components/chassis")
		hang.Value = Map{{"kind", "chassis"}}
		both = append([]Fragment{hang}, both...)
	}
	// A signal goes with its row, or the tree names a signal it does not hold.
	if !p.putAll(both...) {
		return
	}
	p.run().signals[m.hw+" "+id] = true
	p.run().chassis[m.hw] = p.run().chassis[m.hw] || chassis
	p.run().rows[m.set+"\x00"+m.q.ID()] = true
}

// signalHeld says whether the hardware file hw holds the signal id, or the run proposes it.
func (p *proposer) signalHeld(hw, id string) bool {
	return p.run().signals[hw+" "+id] || nodeAt(p.now(hw), "/signals/"+escaped(id)) != nil
}

// listedIn is the set that binds the measure at place, of the set the run lists the capture in, as gaps would name it
// with the capture listed, and whether a row of the sets the capture would start on binds it already.
func (p *proposer) listedIn(place string) (string, bool) {
	path, _, _ := strings.Cut(place, "#")
	owner := string(answerer.BMC)
	for _, r := range p.resources() {
		if r.Path == path {
			owner = r.Controller
		}
	}
	set := measureSet(*p.listedAs, owner, relayLevels(p.o.store, p.resources()))
	tree := treeOfFile(set)
	for _, b := range p.bundles(tree) {
		if !slices.Contains(slices.Collect(maps.Values(b.sets)), p.listedAs.file) {
			continue
		}
		for _, file := range slices.Sorted(maps.Values(b.sets)) {
			if p.boundIn(file, false)[place] {
				return set, true
			}
		}
	}
	return set, false
}

// boundIn are the places the rows of the set file, as the run holds it, bind over the capture, or those of a pattern
// alone where holed, read once a capture: what the capture proposes after is rows of one place each, of places it
// proposes once.
func (p *proposer) boundIn(file string, holed bool) map[string]bool {
	if p.sibling == nil {
		p.sibling = map[string]map[string]bool{}
	}
	rr := p.rowsOf(file)
	key := fmt.Sprintf("%s\x00%v", file, holed)
	if b, ok := p.sibling[key]; ok {
		return b
	}
	rows := rr.rows
	if holed {
		rows = rr.holed
	}
	b := generate.Bound(p.resources(), rows)
	p.sibling[key] = b
	return b
}

// besideOf is where another bundle that selects set binds place, in a set file at of its own: a row there would bind the
// place twice where a check starts that bundle. The row goes instead in own, the set that lists the capture, sharing
// held, the signal a row of that place alone binds it to; or why it cannot. at is "" where no other bundle binds it.
func (p *proposer) besideOf(set, hw, place string) (own, why, held, at string) {
	own = p.holder(treeOfFile(set))
	for _, b := range p.bundles(treeOfFile(set)) {
		files := slices.Sorted(maps.Values(b.sets))
		if !slices.Contains(files, set) {
			continue
		}
		for _, file := range files {
			// The capture's own start selects set, so set binds the place only by a row of the run, which quantity holds.
			if !p.boundIn(file, false)[place] {
				continue
			}
			if own == "" || slices.Contains(files, own) {
				return set, "a set of another bundle that selects the set binds the place, and the bundle selects the " +
					"set that lists the capture too: bind it by hand", "", file
			}
			if s, ok := p.literalRow(file, hw, place); ok {
				return own, "", s, file
			}
			return own, "a row of a pattern, or of no signal, binds the place in a set of another bundle that selects " +
				"the set: bind it in this set by hand, to what that row binds it to", "", file
		}
	}
	return "", "", "", ""
}

// holder is the set file of the tree that lists the capture, as the run holds it, or "" where none does.
func (p *proposer) holder(tree string) string {
	if p.listedAs != nil && treeOfFile(p.listedAs.file) == tree {
		return p.listedAs.file
	}
	for _, h := range p.o.sets.names {
		if treeOfFile(h.file) == tree {
			return h.file
		}
	}
	return ""
}

// literalRow is the signal that a row of the set file binds place to by that place alone, where the hardware file hw holds
// the signal or the run proposes it.
func (p *proposer) literalRow(file, hw, place string) (string, bool) {
	for _, r := range p.rowsOf(file).rows {
		s, ok := strings.CutPrefix(r.Source, "q:")
		if r.At == place && ok && generate.Literal(r) && p.signalHeld(hw, s) {
			return s, true
		}
	}
	return "", false
}

// shared is the signal a set of another level of set's controller binds place to by a row of that place alone, which
// a row of set shares, where the tree holds it; or why none is proposed, where a row of a pattern binds it there.
func (p *proposer) shared(set, hw, place string) (string, string) {
	dir := path.Dir(set)
	es, _ := p.names(dir)
	for _, name := range es {
		file := dir + "/" + name
		if file == set || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		if s, ok := p.literalRow(file, hw, place); ok {
			return s, ""
		}
		if p.boundIn(file, true)[place] {
			return "", "a row of a pattern binds the place in the set of another level of the controller: bind it in " +
				"this set by hand, to the signal that row names"
		}
	}
	return "", ""
}

// counterRows are the counter table's rows of a hardware file, each by name with its patterns.
func counterRows(hw *yaml.Node) map[string][]string {
	out := map[string][]string{}
	n := nodeAt(hw, "/counters")
	if n == nil || n.Kind != yaml.MappingNode {
		return out
	}
	for k, v := range pairs(n) {
		if s := nodeAt(v, "/signals"); s != nil {
			for _, x := range s.Content {
				out[k.Value] = append(out[k.Value], x.Value)
			}
		}
	}
	return out
}

// heldBy is the row of the counter table that holds the signal id, and whether one does.
func heldBy(rows map[string][]string, id string) (string, bool) {
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		for _, pat := range rows[name] {
			if ok, _ := path.Match(pat, id); ok {
				return name, true
			}
		}
	}
	return "", false
}

func (p *proposer) states(g Gap) {
	h, ok := p.entry(g)
	if !ok {
		return
	}
	var missing List
	var names []string
	for _, st := range p.o.rep.States {
		if !slices.Contains(h.entry.States, st) {
			missing, names = append(missing, st), append(names, st)
		}
	}
	listed := g.fragment(g.File, g.Pointer)
	listed.Value = missing
	p.put(listed)
	file := treeOfFile(g.File) + "/states.yaml"
	if p.doc(file) == nil {
		register := g.fragment(file, "")
		register.Create, register.Value = true, document("States", Member{"entries", stateEntries(names)})
		p.judge(register, "say what each state is")
		return
	}
	for _, st := range names {
		if nodeAt(p.doc(file), "/entries/"+escaped(st)) == nil {
			state := g.fragment(file, "/entries/"+escaped(st))
			state.Value = stateWhat()
			p.judge(state, "say what each state is")
		}
	}
}

// entry is the set entry a gap's pointer, /captures/<n>/..., names in its file.
func (p *proposer) entry(g Gap) (held, bool) {
	for _, h := range p.o.sets.names {
		if h.file == g.File && strings.HasPrefix(g.Pointer, fmt.Sprintf("/captures/%d/", h.index)) {
			return h, true
		}
	}
	return held{}, false
}

func (p *proposer) level(g Gap) {
	id := path.Base(g.Pointer)
	// The key rule cuts a relay's version to a token, which is an id a set can be named by.
	if level := relayLevels(p.o.store, p.resources())[id]; level != "" {
		f := g.fragment(g.File, g.Pointer)
		f.Value = level
		p.put(f)
	}
}
