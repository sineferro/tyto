// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
)

// familyAt is a fragment of g at the place at of the family file. A capture read as a baseline is proposed a family of
// the roost's first, with the tag that reads the capture as it and the trees that name the capture moved onto it; where
// the file is there already, the tag alone.
func (p *proposer) familyAt(g Gap, at string) Fragment {
	baseline := p.o.table.Origins[p.o.store.Family()] == profile.Embedded
	if baseline && !p.created {
		p.created = true
		name := strings.TrimSuffix(path.Base(p.family), ".yaml")
		then := "tyto capture tag --in " + roost.SanitizedDir + "/" + p.o.name + " --family " + name
		if p.doc(p.family) == nil {
			p.put(Fragment{Class: g.Class, Count: g.Count, File: p.family, Create: true,
				Value:      Map{{"apiVersion", yamlread.APIVersion}, {"kind", "Family"}, {"baseline", p.o.store.Family()}},
				Judgements: []string{"the capture is read as a baseline: its forms go in a family of the roost's"},
				Then:       then})
		} else {
			p.put(Fragment{Class: g.Class, Count: g.Count, File: p.family,
				Judgements: []string{"the family is there, but the capture is still read as the baseline: tag it, then " +
					"propose again"},
				Then: then})
			p.staged = true
		}
		p.moved(g, name)
	}
	return Fragment{Class: g.Class, Count: g.Count, File: p.family, At: p.statedAt(at)}
}

// statedAt is the place of the family file whose value is in force for the capture, of those at the defaults' place at:
// its image's entry's where that states one, as an image's value stands over the default.
func (p *proposer) statedAt(at string) string {
	img, ok := p.o.store.Image()
	return p.placeOf(at, img, ok)
}

// placeOf is statedAt for a capture of the image img, where ok.
func (p *proposer) placeOf(at string, img importer.Image, ok bool) string {
	rest, defaults := strings.CutPrefix(at, "/defaults/")
	if i := p.imageIndex(img, ok); defaults && i >= 0 {
		if in := fmt.Sprintf("/images/%d/profile/%s", i, rest); nodeAt(p.doc(p.family), in) != nil {
			return in
		}
	}
	return at
}

// speaking are the shapes of the captures of the family whose value of those at the defaults' place at stands at place.
func (p *proposer) speaking(at, place string) []shapes {
	var out []shapes
	for _, s := range p.familyShapes() {
		if p.placeOf(at, s.image, s.imaged) == place {
			out = append(out, s)
		}
	}
	return out
}

// familyShapes are the shapes of each capture of the roost read as the capture's family, in name order whichever of
// them it is, so that what is proposed over them is the same whichever of them it is proposed for: each read as it
// verifies with its own waivers, the capture proposed for too where the run was given others. A capture read as a
// baseline is read alone, as it gets a family of its own.
func (p *proposer) familyShapes() []shapes {
	if p.shapes != nil {
		return p.shapes
	}
	names, err := capturesOf(p.o.req.Roost)
	if err != nil || p.o.table.Origins[p.o.store.Family()] == profile.Embedded {
		names = []string{p.o.name}
	}
	p.shapes = []shapes{}
	for _, name := range names {
		var s shapes
		if name == p.o.name && p.o.req.Waivers == "" {
			s = shapesOf(p.o.store)
		} else if o := p.alone(name); o.read && o.family == p.o.store.Family() {
			s = o.shapes
		} else {
			if o.refused {
				p.left++
			}
			continue
		}
		s.name = name
		p.shapes = append(p.shapes, s)
	}
	return p.shapes
}

// unread is the judgement on the captures of the roost left out of what is read over the family, none where none is.
func (p *proposer) unread() []string {
	if p.familyShapes(); p.left == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%d captures of the roost do not verify alone, or do not read, so what is read over the "+
		"family leaves them out", p.left)}
}

// shapes is what one capture shows of how its controllers answer, as forms alone, which a proposal over its family reads
// of each of its captures: its image, its error bodies, not-found answer and tags by controller, its unauthorised answer,
// and its pages; and, for a key to be fitted to, the texts that may name its image.
type shapes struct {
	image  importer.Image
	imaged bool
	errs   map[string][]errBody
	unauth *answerShape // the BMC's unauthorised answer, nil for none
	missed map[string]*answerShape
	tags   map[string]*tagTally
	pages  []pageShape
	name   string
	images []imageText // the texts its BMC gives that may name its image
	models [2]string   // the paths of the system and chassis whose models a key reads
}

// errBody is an error body, by its code and its messages' ids, each "" where it has none and "?" where it is no
// registry's form.
type errBody struct {
	code string
	ids  []string
}

// shapesOf is the shapes of the capture s holds. Its error bodies are those of its failures in the Redfish form and of
// its answers to the unknown path and to no credentials, which name codes and messages of the same registries.
func shapesOf(s *importer.Store) shapes {
	img, ok := s.Image()
	out := shapes{image: img, imaged: ok, errs: map[string][]errBody{}, missed: map[string]*answerShape{},
		tags: map[string]*tagTally{}, images: imageTextsOf(s), models: [2]string{modelOf(s, "Systems"), modelOf(s, "Chassis")}}
	add := func(r importer.Resource) {
		if b, ok := errBodyOf(r); ok {
			out.errs[ownerOf(r)] = append(out.errs[ownerOf(r)], b)
		}
	}
	for _, r := range s.Failures() {
		if r.Form == importer.FormRedfish {
			add(r)
		}
	}
	for _, pr := range s.Probes() {
		if pr.Answer != nil && (pr.ID == capdir.ProbeUnknownPath || pr.ID == capdir.ProbeNoCredentials) {
			add(*pr.Answer)
		}
	}
	if a := probeOf(s.Probes(), capdir.ProbeNoCredentials, string(answerer.BMC)); a != nil &&
		a.Status == http.StatusUnauthorized {
		out.unauth = answerShapeOf(*a)
	}
	for _, pr := range s.Probes() {
		if a := pr.Answer; pr.ID == capdir.ProbeUnknownPath && a != nil && a.Status == http.StatusNotFound &&
			out.missed[ownerOf(*a)] == nil {
			sh := missedShapeOf(*a, ownHead(s.Resources(), ownerOf(*a)))
			sh.others = otherForms(s.Failures(), ownerOf(*a), a.Form)
			out.missed[ownerOf(*a)] = sh
		}
	}
	for _, r := range s.Resources() {
		if tag := header(r.Headers, "ETag"); tag != "" {
			if out.tags[ownerOf(r)] == nil {
				out.tags[ownerOf(r)] = newTally()
			}
			out.tags[ownerOf(r)].add(r, tag)
		}
	}
	for _, r := range slices.Concat(s.Resources(), s.Queries()) {
		if x, ok := pageShapeOf(r); ok {
			out.pages = append(out.pages, x)
		}
	}
	return out
}

// errBodyOf is the error body r answers with, where it is one.
func errBodyOf(r importer.Resource) (errBody, bool) {
	if r.Defect != "" {
		return errBody{}, false
	}
	m, _ := object(r.Body)
	e, ok := memberOf(m, "error").(Map)
	if !ok {
		return errBody{}, false
	}
	form := func(v any) string {
		switch s, ok := v.(string); {
		case !ok:
			return ""
		case len(s) <= maxRegistry && registryID.MatchString(s):
			return s
		}
		return "?"
	}
	b := errBody{code: form(memberOf(e, "code"))}
	infos, _ := memberOf(e, "@Message.ExtendedInfo").(List)
	for _, x := range infos {
		if x, ok := x.(Map); ok {
			if id := form(memberOf(x, "MessageId")); id != "" && len(b.ids) < maxIDs {
				b.ids = append(b.ids, id)
			}
		}
	}
	return b, true
}

// moved proposes the controllers of each tree naming the capture that are on its baseline onto the family name.
func (p *proposer) moved(g Gap, name string) {
	var trees []string
	for _, h := range p.o.sets.names {
		if tree := strings.Join(strings.SplitN(h.file, "/", 3)[:2], "/"); !slices.Contains(trees, tree) {
			trees = append(trees, tree)
		}
	}
	for _, tree := range trees {
		file := tree + "/topology.yaml"
		cs := nodeAt(p.doc(file), "/controllers")
		if cs == nil || cs.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i+1 < len(cs.Content); i += 2 {
			if text(nodeAt(cs.Content[i+1], "/family")) == p.o.store.Family() {
				p.put(Fragment{Class: g.Class, Count: g.Count, File: file, Replace: true,
					At: "/controllers/" + escaped(cs.Content[i].Value) + "/family", Value: name})
			}
		}
	}
}

// imageEntry is the index of the family's image entry for the capture's image, -1 for none.
func (p *proposer) imageEntry() int { return p.imageIndex(p.o.store.Image()) }

// imageIndex is the index of the family's image entry for the image img, where ok, -1 for none.
func (p *proposer) imageIndex(img importer.Image, ok bool) int {
	if !ok {
		return -1
	}
	return entryIn(p.doc(p.family), img)
}

// entryIn is the index of the entry for the image img in the family file doc, -1 for none.
func entryIn(doc *yaml.Node, img importer.Image) int {
	n := nodeAt(doc, "/images")
	if n == nil || n.Kind != yaml.SequenceNode {
		return -1
	}
	for i, e := range n.Content {
		if text(nodeAt(e, "/line")) == img.Line && text(nodeAt(e, "/channel")) == img.Channel &&
			text(nodeAt(e, "/version")) == img.Version {
			return i
		}
	}
	return -1
}

// reads is what a propose run has read of the roost's captures, so that it verifies none twice: the captures verified,
// by verifiedKey, and what it read of each.
type reads struct {
	verified map[string]bool
	others   map[string]other
	alone    map[string]other // the captures others holds as read with the run's waivers, as read with their own
	used     *usage
	proposed *proposed
	// applied are the files the run proposes into, by path, as they would be with what it has proposed applied.
	applied map[string]*yaml.Node
	rows    map[string]*rowsRead          // the stated rows of each set file as the run holds it, read once
	listed  map[string][]platform.Capture // the captures each set file lists as the run holds it, read once
	trees   map[string][]bundleOf         // the bundles of each tree as the run holds it, read once
	served  map[string]*served            // what each capture a set lists holds, read once a run
	held    int                           // the bytes of what served holds
	full    bool                          // whether the run has read as much of them as it may
	roost   *roost.Roost                  // the roost the captures served reads are read from, within one budget
}

// r is the run's reads, made where a proposer stands alone.
func (p *proposer) r() *reads {
	if p.reads == nil {
		p.reads = &reads{}
	}
	rd := p.reads
	if rd.applied == nil {
		rd.applied, rd.rows, rd.listed = map[string]*yaml.Node{}, map[string]*rowsRead{}, map[string][]platform.Capture{}
		rd.trees, rd.served = map[string][]bundleOf{}, map[string]*served{}
	}
	return rd
}

// other is what a run reads of a capture of the roost beside the one proposed for, where it could be read: its family,
// the model it shows, and, once asked for, the texts its relays' members give, by memberKey.
type other struct {
	read    bool
	refused bool // whether it could not be read, as a capture of no family of the roost can
	waived  bool // whether it was read with the waivers the run was given for it, not its own
	family  string
	model   [2]string
	texts   map[string]string
	shapes  shapes
}

// other is the capture name as the run reads it, with its relays' texts where texts asks for them: opened once a run for
// each, as its report verifies once a run.
func (p *proposer) other(name string, texts bool) other {
	if o, ok := p.reads.others[name]; ok && (!o.read || !texts || o.texts != nil) {
		return o
	}
	x := p.read(name, texts)
	p.reads.others[name] = x
	return x
}

// alone is the capture name as other reads it, but read as it verifies with its own waivers where other's reading was
// made with those the run was given for it: once a run.
func (p *proposer) alone(name string) other {
	if o := p.other(name, false); !o.waived {
		return o
	}
	if o, ok := p.reads.alone[name]; ok {
		return o
	}
	if p.reads.alone == nil {
		p.reads.alone = map[string]other{}
	}
	p.reads.alone[name] = p.read(name, false)
	return p.reads.alone[name]
}

// read opens the capture name as it verifies with its own waivers, and reads it, with its relays' texts where texts asks.
func (p *proposer) read(name string, texts bool) other {
	var x other
	// Each capture verifies with its own waivers, so the ones the run was given for its capture are not passed on.
	req := Request{Roost: p.o.req.Roost, Capture: name, Denylist: p.o.req.Denylist}
	switch o, err := open(req, false, p.reads.verified); {
	case err == nil:
		x = other{read: true, family: o.store.Family(), model: modelsOf(o.store), shapes: shapesOf(o.store)}
		if texts {
			x.texts = relayTexts(o.store, o.table.Rules[o.store.Family()])
		}
		o.close()
	case !errors.Is(err, ErrFamily) && !errors.Is(err, ErrUntaggable):
		x.refused = true
	}
	return x
}
