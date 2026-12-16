// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"cmp"
	"errors"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/roost"
)

// The judgements of a measure whose row a check would refuse, or that a run cannot tell of.
const (
	overRows = "what is counted here would take the stated rows of a bundle that selects the set past the bound they " +
		"are read within, so none of it is proposed: bind the places with a pattern, one row for many"
	unserved = "a capture the set's bundles start shows no such place, and a stated row must match one in each: bind " +
		"the places with a pattern each capture matches, or by hand"
	unread = "the captures the set's bundles start hold more than a run reads of them, so none of it is proposed: bind " +
		"it by hand"
)

// maxServed is the bytes of the places and paths a run holds of the captures sets list, which it reads each of once.
var maxServed = 64 << 20

// bundleOf is a bundle of a tree: its file, and the set file of each controller it selects, by controller.
type bundleOf struct {
	file string
	sets map[string]string
}

// bundles are the bundles of the tree as the run holds it.
func (p *proposer) bundles(tree string) []bundleOf {
	rd := p.r()
	if bs, ok := rd.trees[tree]; ok {
		return bs
	}
	var out []bundleOf
	es, err := p.names(tree + "/bundles")
	if err != nil && !errors.Is(err, fs.ErrNotExist) || len(es) > 64 {
		p.err = cmp.Or(p.err, ErrSets)
	}
	for _, name := range es {
		file := tree + "/bundles/" + name
		cs := nodeAt(p.now(file), "/controllers")
		if !strings.HasSuffix(name, ".yaml") || cs == nil || cs.Kind != yaml.MappingNode {
			continue
		}
		b := bundleOf{file: file, sets: map[string]string{}}
		for i := 0; i+1 < len(cs.Content); i += 2 {
			b.sets[cs.Content[i].Value] = tree + "/controllers/" + cs.Content[i].Value + "/" + cs.Content[i+1].Value + ".yaml"
		}
		out = append(out, b)
	}
	rd.trees[tree] = out
	return out
}

// rowFits is why a row at place proposed in set would be refused where a check models a start whose bundle selects the
// set, or "" where none would refuse it: a bundle with no room left for a row, or a capture the set's bundles start, or
// may start, that holds no such place where it binds the set's rows. A tree is as the run holds it.
func (p *proposer) rowFits(set, place string) string {
	tree := treeOfFile(set)
	path, _, _ := strings.Cut(place, "#")
	controller := strings.Split(set, "/")[3]
	for _, b := range p.bundles(tree) {
		files := slices.Sorted(maps.Values(b.sets))
		if !slices.Contains(files, set) {
			continue
		}
		if p.rowRoom(b, files) < 1 {
			return overRows
		}
		for _, file := range files {
			for _, e := range p.entriesOf(file) {
				if e.Sanitized == p.o.name {
					continue
				}
				s, err := p.served(e)
				switch {
				case err != nil:
					return unread
				case s == nil || s.places[place]:
					continue
				}
				// A relay the capture shows dark has its set's rows skipped where the capture holds none of their paths.
				if !s.answered[controller] && !s.paths[path] && !holdsAny(s.paths, p.rowsOf(set).paths) {
					continue
				}
				return unserved
			}
		}
	}
	return ""
}

// rowRoom is how many more rows of one place each the bundle b, selecting the set files, has room for: the rows left of
// the bound, and the tries and places its rows of a pattern leave, as a binding reads them over the capture.
func (p *proposer) rowRoom(b bundleOf, files []string) int {
	used, literal := 0, 0
	for _, file := range files {
		rr := p.rowsOf(file)
		used, literal = used+rr.used, literal+rr.literal
	}
	if p.holed == nil {
		p.holed = map[string]int{}
	}
	room, ok := p.holed[b.file]
	if !ok {
		var holed []platform.StatedRow
		for _, file := range files {
			holed = append(holed, p.rowsOf(file).holed...)
		}
		room = generate.Room(p.resources(), holed)
		p.holed[b.file] = room
	}
	return min(generate.RowsLeft(nil)-used, room-literal)
}

// holdsAny says whether paths holds any of at.
func holdsAny(paths, at map[string]bool) bool {
	for p := range at {
		if paths[p] {
			return true
		}
	}
	return false
}

// rowsRead are the stated rows of a set file: the rows, the bound they take of a binding's together with the boot
// progress rows they may derive, those of one literal place each, those of a pattern, and their paths.
type rowsRead struct {
	rows    []platform.StatedRow
	used    int
	literal int
	holed   []platform.StatedRow
	paths   map[string]bool
}

// add counts rows among those read.
func (rr *rowsRead) add(rows ...platform.StatedRow) {
	for _, r := range rows {
		rr.rows = append(rr.rows, r)
		rr.used += generate.RowsLeft(nil) - generate.RowsLeft([]platform.StatedRow{r})
		if generate.Literal(r) {
			rr.literal++
		} else {
			rr.holed = append(rr.holed, r)
		}
		path, _, _ := strings.Cut(r.At, "#")
		rr.paths[path] = true
	}
}

// rowsOf are the stated rows of the set file as the run holds it, read once.
func (p *proposer) rowsOf(file string) *rowsRead {
	rd := p.r()
	if rr, ok := rd.rows[file]; ok {
		return rr
	}
	rr := &rowsRead{paths: map[string]bool{}}
	rr.add(statedOf(p.now(file))...)
	rd.rows[file] = rr
	return rr
}

// entriesOf are the captures the set file lists as the run holds it, read once.
func (p *proposer) entriesOf(file string) []platform.Capture {
	rd := p.r()
	if es, ok := rd.listed[file]; ok {
		return es
	}
	es := captureEntries(p.now(file))
	rd.listed[file] = es
	return es
}

// forget drops what the run read of the file f goes in, which f changes, but for the rows and captures f adds to its
// lists, which are counted in.
func (rd *reads) forget(f Fragment) {
	l, list := f.Value.(List)
	added := list && !f.Create && !f.Replace
	if rr, ok := rd.rows[f.File]; ok && added && f.At == "/stated" {
		rr.add(statedOf(nodeOf(Map{{"stated", l}}))...)
	} else {
		delete(rd.rows, f.File)
	}
	if es, ok := rd.listed[f.File]; ok && added && f.At == "/captures" {
		rd.listed[f.File] = append(es, captureEntries(nodeOf(Map{{"captures", l}}))...)
	} else {
		delete(rd.listed, f.File)
	}
	if t := treeOfFile(f.File); strings.HasPrefix(f.File, t+"/bundles/") {
		delete(rd.trees, t)
	}
}

// served is what a capture a set lists holds: the places at the paths it shows measures at, every path it holds, and
// the controllers that answered in it.
type served struct {
	places, paths, answered map[string]bool
}

// served is what the capture of entry e holds, read once a run; nil for one the checkout does not hold or that does not
// resolve, which a check passes over or refuses, and an error where the run has read as much as it may.
func (p *proposer) served(e platform.Capture) (*served, error) {
	rd := p.r()
	key := strings.Join(append([]string{e.Machine, e.Sanitized}, slices.Sorted(slices.Values(e.On))...), "\x00")
	if s, ok := rd.served[key]; ok {
		return s, nil
	}
	if rd.full {
		return nil, ErrBounds
	}
	if rd.roost == nil {
		r, err := roost.Open(p.o.req.Roost)
		if err != nil {
			return nil, err
		}
		r.LimitCaptures(2 * importer.DefaultLimits().Bytes)
		rd.roost = r
	}
	res, err := admission.Resolve(rd.roost, admission.Request{Capture: &admission.Capture{Machine: e.Machine,
		On: e.On, Sanitized: e.Sanitized}})
	if room, bounded := rd.roost.CaptureRoom(); err != nil && bounded && room == 0 {
		rd.full = true
		return nil, ErrBounds
	}
	if err != nil {
		rd.served[key] = nil
		return nil, nil
	}
	s := &served{places: map[string]bool{}, paths: map[string]bool{}, answered: map[string]bool{}}
	var rs []generate.Resource
	bodies := map[string][]byte{}
	for _, r := range res.Store().Resources() {
		if r.Defect != "" {
			continue
		}
		owner := ownerOf(r)
		rs = append(rs, generate.Resource{Path: r.Path, Body: r.Body, Controller: owner})
		s.paths[r.Path], s.answered[owner], bodies[r.Path] = true, true, r.Body
		rd.held += len(r.Path)
	}
	read := map[string]bool{}
	for _, q := range generate.Aliases(rs, res.Table().Rules[res.Store().Family()].Aliases).Quantities {
		path, _, _ := strings.Cut(q.ID(), "#")
		if read[path] {
			continue
		}
		read[path] = true
		for _, at := range generate.Pointers(bodies[path]) {
			s.places[path+"#"+at] = true
			rd.held += len(path) + len(at)
		}
	}
	if rd.held > maxServed {
		rd.full = true
		return nil, ErrBounds
	}
	rd.served[key] = s
	return s, nil
}

// statedOf are the stated rows of a set file, as it holds them.
func statedOf(doc *yaml.Node) []platform.StatedRow {
	var out []platform.StatedRow
	if n := nodeAt(doc, "/stated"); n != nil && n.Kind == yaml.SequenceNode {
		for _, r := range n.Content {
			var row platform.StatedRow
			_ = r.Decode(&row) // a row that does not decode is the loader's to refuse; its place still counts
			row.Stated = true
			out = append(out, row)
		}
	}
	return out
}

// captureEntries are the captures a set file lists.
func captureEntries(doc *yaml.Node) []platform.Capture {
	var out []platform.Capture
	if n := nodeAt(doc, "/captures"); n != nil && n.Kind == yaml.SequenceNode {
		for _, c := range n.Content {
			var e platform.Capture
			if c.Decode(&e) == nil {
				out = append(out, e)
			}
		}
	}
	return out
}
