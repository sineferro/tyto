// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/internal/yamlread"
)

// resources are the capture's answers as the generator reads them.
func (p *proposer) resources() []generate.Resource {
	if p.rs == nil {
		p.rs = p.o.resources()
	}
	return p.rs
}

func (p *proposer) quantity(g Gap) {
	// A capture no set names has no tree to bind its measures in, so they are judged once, all of them; but where the run
	// lists it, the set it goes in binds them.
	if len(p.o.sets.names) == 0 && p.listedAs == nil {
		if p.measures > 0 {
			p.put(Fragment{Class: g.Class, Count: p.measures, Judgements: []string{"no set names the capture, so no tree " +
				"binds its measures: list it in a set, as its untagged proposal says, then propose again"}})
			p.measures = 0
		}
		return
	}
	if p.qs == nil {
		table := generate.Aliases(p.resources(), p.o.table.Rules[p.o.store.Family()].Aliases)
		p.qs = map[string]*generate.Quantity{}
		for i := range table.Quantities {
			p.qs[table.Quantities[i].ID()] = &table.Quantities[i]
		}
	}
	q := p.qs[g.Pointer]
	if q == nil {
		p.put(Fragment{Class: g.Class, Count: g.Count, File: g.File, Judgements: []string{
			"the place holds characters a proposal does not print: bind it by hand"}})
		return
	}
	if len(p.o.sets.names) == 0 {
		var bound bool
		if g.File, bound = p.listedIn(q.ID()); bound {
			return
		}
	}
	// The gap names the set that binds the measure, of the tree it is a gap of, as measureSet gives it.
	set := g.File
	tree := strings.Join(strings.SplitN(set, "/", 3)[:2], "/") + "/"
	if !strings.HasSuffix(set, ".yaml") {
		p.put(Fragment{Class: g.Class, Count: g.Count, File: set, Judgements: []string{
			"the relay's level is no id a set can be named by: bind it in the set of its level by hand"}})
		return
	}
	hw := tree + "hardware.yaml"
	frag := func(file, at string) Fragment { return Fragment{Class: g.Class, Count: g.Count, File: file, At: at} }
	if p.now(set) == nil || p.now(hw) == nil {
		f := frag(set, "/stated")
		f.Judgements = []string{"the tree has no set of the controller, or no hardware file, to bind it in"}
		p.put(f)
		return
	}
	proposed := func() bool {
		if p.run().rows[set+"\x00"+q.ID()] {
			p.withheld(set, Fragment{Class: g.Class, Count: g.Count}, "another capture of the run proposes its row: "+
				"apply that, and the gap closes")
			return true
		}
		return false
	}
	if proposed() {
		return
	}
	shares := "the set of another level of the controller binds the place to the signal, which this row shares"
	shared, why := p.shared(set, hw, q.ID())
	if own, beside, held, at := p.besideOf(set, hw, q.ID()); at != "" {
		shared, why, shares = held, beside, "a set of another bundle that selects "+set+" binds the place to the "+
			"signal, which this row shares in the set that lists the capture"
		set = own
		if proposed() {
			return
		}
	}
	rows := counterRows(p.now(hw))
	counter := q.Kind == generate.Counter
	if why != "" {
		p.withheld(set, Fragment{Class: g.Class, Count: g.Count}, why)
		return
	} else if shared != "" {
		if why := p.rowFits(set, q.ID()); why != "" {
			p.withheld(set, Fragment{Class: g.Class, Count: g.Count}, why)
			return
		}
		row := frag(set, "/stated")
		row.Value = List{Map{{"at", q.ID()}, {"source", "q:" + shared}, {"form", "as-captured"}}}
		row.Judgements = []string{shares}
		if p.putAll(row) {
			p.run().rows[set+"\x00"+q.ID()] = true
		}
		return
	}
	taken := func(id string) bool {
		if p.run().signals[hw+" "+id] || nodeAt(p.now(hw), "/signals/"+escaped(id)) != nil {
			return true
		}
		_, held := heldBy(rows, id)
		return !counter && held
	}
	id, free := signalName(q.ID(), taken)
	if !free {
		first, _ := signalName(q.ID(), func(string) bool { return false })
		f := frag(hw, "/signals/"+escaped(first))
		f.Judgements = []string{"a row of the counter table takes every name the gauge could have: narrow its pattern, " +
			"or name the signal by hand"}
		p.put(f)
		return
	}
	sig := frag(hw, "/signals/"+escaped(id))
	switch {
	case counter:
		sig.Value = Map{{"from", "counter(0)"}}
		sig.Judgements = []string{"one capture shows no rate: give the counter the rate it counts at"}
		if _, held := heldBy(rows, id); !held {
			sig.Judgements = append(sig.Judgements,
				"no row of the counter table holds it, so it never resets: add it to the row of what resets it")
		}
	default:
		value, why := readingOf(p.resources(), *q)
		if value == "" {
			sig.Judgements = []string{why}
			p.put(sig)
			return
		}
		sig.Value = Map{{"from", value}}
	}
	if why := p.rowFits(set, q.ID()); why != "" {
		p.withheld(set, sig, why)
		return
	}
	row := frag(set, "/stated")
	row.Value = List{Map{{"at", q.ID()}, {"source", "q:" + id}, {"form", "as-captured"}}}
	both := []Fragment{sig, row}
	chassis := !p.run().chassis[hw] && nodeAt(p.now(hw), "/components/chassis") == nil
	if chassis {
		both = append([]Fragment{{Class: g.Class, Count: g.Count, File: hw, At: "/components/chassis",
			Value: Map{{"kind", "chassis"}}}}, both...)
	}
	// A signal goes with its row, or the tree names a signal it does not hold.
	if !p.putAll(both...) {
		return
	}
	p.run().signals[hw+" "+id] = true
	p.run().chassis[hw] = p.run().chassis[hw] || chassis
	p.run().rows[set+"\x00"+q.ID()] = true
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
			for _, r := range p.rowsOf(file).rows {
				s, ok := strings.CutPrefix(r.Source, "q:")
				if r.At == place && ok && generate.Literal(r) &&
					(p.run().signals[hw+" "+s] || nodeAt(p.now(hw), "/signals/"+escaped(s)) != nil) {
					return own, "", s, file
				}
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
		for _, r := range p.rowsOf(file).rows {
			s, ok := strings.CutPrefix(r.Source, "q:")
			if r.At == place && ok && generate.Literal(r) &&
				(p.run().signals[hw+" "+s] || nodeAt(p.now(hw), "/signals/"+escaped(s)) != nil) {
				return s, ""
			}
		}
		if p.boundIn(file, true)[place] {
			return "", "a row of a pattern binds the place in the set of another level of the controller: bind it in " +
				"this set by hand, to the signal that row names"
		}
	}
	return "", ""
}

// resources are the capture's answers, as the generator reads them.
func (o *opened) resources() []generate.Resource {
	var rs []generate.Resource
	for _, r := range o.store.Resources() {
		if r.Defect == "" {
			rs = append(rs, generate.Resource{Path: r.Path, Body: r.Body, Controller: ownerOf(r)})
		}
	}
	return rs
}

// counterRows are the counter table's rows of a hardware file, each by name with its patterns.
func counterRows(hw *yaml.Node) map[string][]string {
	out := map[string][]string{}
	n := nodeAt(hw, "/counters")
	if n == nil || n.Kind != yaml.MappingNode {
		return out
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if s := nodeAt(n.Content[i+1], "/signals"); s != nil {
			for _, x := range s.Content {
				out[n.Content[i].Value] = append(out[n.Content[i].Value], x.Value)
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
	p.put(Fragment{Class: g.Class, Count: g.Count, File: g.File, At: g.Pointer, Value: missing})
	file := strings.Join(strings.SplitN(g.File, "/", 3)[:2], "/") + "/states.yaml"
	what := Map{{"what", "named by the capture's tag: say what it is"}}
	why := []string{"say what each state is"}
	if p.doc(file) == nil {
		entries := Map{}
		for _, st := range names {
			entries = append(entries, Member{st, what})
		}
		p.put(Fragment{Class: g.Class, Count: g.Count, File: file, Create: true, Judgements: why,
			Value: Map{{"apiVersion", yamlread.APIVersion}, {"kind", "States"}, {"entries", entries}}})
		return
	}
	for _, st := range names {
		if nodeAt(p.doc(file), "/entries/"+escaped(st)) == nil {
			p.put(Fragment{Class: g.Class, Count: g.Count, File: file, At: "/entries/" + escaped(st), Value: what,
				Judgements: why})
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
		p.put(Fragment{Class: g.Class, Count: g.Count, File: g.File, At: g.Pointer, Value: level})
	}
}
