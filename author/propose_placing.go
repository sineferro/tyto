// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"path"
	"slices"
	"strings"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/redfish"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/roostcheck"
)

// undeclarable is the judgement on a broken body at a path no set can declare.
const undeclarable = "a body the capture breaks is at a path no set can declare as it stands: declare it by hand"

// untagged proposes the capture into the one set it fits, of a tree whose captures show its model, as scaffold lists a
// capture, where the tree takes the entry: the conditions the capture shows on that tree, and the declarations of the
// bodies it breaks. Where its model is not shown or not the tree's, several sets fit, the tree would refuse the entry, or it
// shows the conditions of a capture the set lists, it is judged.
func (p *proposer) untagged(g Gap) {
	fs := append([]Fragment{p.placing()}, p.placedWith...)
	for i := range fs {
		fs[i].Class, fs[i].Count = g.Class, g.Count
	}
	if p.putAll(fs...) && p.entryOf != nil {
		p.listedAs = &held{file: fs[0].File, entry: *p.entryOf}
	}
}

// placing is the untagged proposal of the capture, its class and count left to the gap's, made once: an unlinked set's
// judgement holds to it.
func (p *proposer) placing() Fragment {
	if p.placed == nil {
		f := p.placement()
		p.placed = &f
	}
	return *p.placed
}

// judging makes untagged proposals that are a judgement alone, at the set file given, "" where none is chosen.
func judging(file string) func(string) Fragment {
	return func(why string) Fragment { return Fragment{File: file, At: "/captures", Judgements: []string{why}} }
}

// placement is the capture's entry in the set that fits it, or else a set of its own level, or the judgement that says why
// neither is proposed.
func (p *proposer) placement() Fragment {
	c, instead, chosen := p.choosing(judging(""))
	if !chosen {
		return instead
	}
	return p.entering(c)
}

// choosing is the one set the capture fits and shows the model of. Where there is none, chosen is false and instead is what to
// propose: a set of the capture's level, where its tree has none, or a judgement.
func (p *proposer) choosing(judge func(string) Fragment) (set capSet, instead Fragment, chosen bool) {
	sets := p.fitting()
	_, imaged := p.o.store.Image()
	if len(sets) == 0 && !imaged && p.o.rules().Key.Image.Pattern != "" {
		return capSet{}, judge("the family's key does not read the capture's image, which a set is keyed by: close its " +
			"unkeyed gap, then propose again"), false
	}
	if len(sets) == 0 {
		if l, ok := p.levelSet(judge); ok {
			return capSet{}, l, false
		}
		return capSet{}, judge("no set that lists captures fits the capture's family and image: scaffold a tree from it, " +
			"or list it in a set by hand"), false
	}
	own := modelsOf(p.o.store)
	if own == ([2]string{}) {
		return capSet{}, judge("the capture shows no system or chassis model to hold to the captures of a tree"), false
	}
	var placed []capSet
	why := ""
	for _, c := range sets {
		switch fits, unfit := p.modelled(c, own); {
		case fits:
			placed = append(placed, c)
		case why == "":
			why = unfit
		}
	}
	switch {
	case len(placed) == 0:
		if l, ok := p.levelSet(judge); ok {
			return capSet{}, l, false
		}
		return capSet{}, judge(why), false
	case len(placed) > 1:
		var files []string
		for _, c := range placed {
			files = append(files, c.file)
		}
		return capSet{}, judge("the sets " + strings.Join(files, ", ") + " fit the capture and show its model: add it to " +
			"the tree of its own platform"), false
	}
	return placed[0], Fragment{}, true
}

// entering is the capture's entry in the set c, as scaffold lists a capture, or the judgement where the tree would not take
// it. A set that lists a machine and no capture is replaced by one that lists the capture first.
func (p *proposer) entering(c capSet) Fragment {
	f := Fragment{File: c.file, At: "/captures"}
	judge := judging(c.file)
	sh, err := shapeOf(p.o, Request{})
	if err != nil {
		return judge("the capture does not read as a set's entry: list it once its other gaps are closed")
	}
	pl, err := p.treeOf(c.tree)
	if err != nil {
		return judge("the tree of the set does not load: roost check says why")
	}
	for _, r := range sh.relays {
		if _, held := pl.Topology.Controllers[r.id]; !held {
			return judge("the capture shows the relay " + r.id + ", which the tree does not hold")
		}
	}
	if !sh.declaring(p.o.rep.Undeclared) {
		return judge(undeclarable)
	}
	// The host is off where the tree reads it off, at every place it binds the host's power to, as a start holds the entry.
	sh.off = admission.HostOff(pl, p.o.store)
	e := sh.entry(p.o.name)
	held := p.entriesOf(c.file)
	if same := slices.IndexFunc(held, func(l platform.Capture) bool { return platform.SameConditions(l, e) }); same >= 0 {
		lists := "the set lists"
		if !slices.ContainsFunc(c.set.Captures, func(l platform.Capture) bool { return l.Sanitized == held[same].Sanitized }) {
			lists = "the run proposes into the set"
		}
		return judge("the capture " + held[same].Sanitized + ", which " + lists + ", shows the same conditions: " +
			"where the two are of separate units, tag each with its own (tyto capture tag --in " + roostdir.SanitizedDir +
			"/<name> --unit <label>) and give the entry listed its unit, then propose again; else list only one of them")
	}
	id := c.controller + "/" + strings.TrimSuffix(path.Base(c.file), ".yaml")
	listed := append(slices.Clone(held), e)
	machines := !slices.ContainsFunc(c.set.Captures, func(l platform.Capture) bool { return l.Sanitized != "" })
	if machines {
		listed = append([]platform.Capture{e}, c.set.Captures...)
	}
	if err := pl.CheckCaptures(c.controller, id, listed); err != nil {
		return judge("the tree refuses the entry: " + err.Error())
	}
	entries := List{entryMap(e)}
	if machines {
		entries = List{}
		for _, l := range listed {
			entries = append(entries, entryMap(l))
		}
		f.Replace, f.Judgements = true, []string{"the set lists a machine and no capture: the capture is proposed as its " +
			"primary, which tyto roost compare holds the tree to in place of the machine; check the machine was made of it"}
	}
	f.Value = entries
	if why := p.startsOn(c.tree, id, e, f); why != "" {
		return judge(why)
	}
	p.entryOf = &e
	return f
}

// startsOn is why the tree, as the run holds it with with applied, would not model the capture as e lists it in the
// set holder where a check starts it: "" where it would.
func (p *proposer) startsOn(tree, holder string, e platform.Capture, with ...Fragment) string {
	fsys, err := p.treeFS(tree, with...)
	var bundle string
	if err == nil {
		bundle, err = roostdir.Starting(fsys, holder, e)
	}
	switch {
	case err != nil:
		return "the tree does not load with the capture listed: roost check says why once it is"
	case bundle == "":
		return "no bundle of the tree is at the levels the capture shows, with the set's captures: add one, or list it " +
			"by hand"
	}
	if why := roostcheck.Models(p.o.roost, admission.Request{Platform: tree, Bundle: bundle,
		Capture: &admission.Capture{Sanitized: p.o.name}, Tree: fsys}); why != "" {
		return "roost check would refuse the capture listed, at platforms/" + tree + "/bundles/" + bundle + ".yaml: " +
			why + ": list it by hand once the tree models it"
	}
	return ""
}

// treeOf is the platform tree of the roost named tree, as the roost loads it at its first bundle: what an entry is held
// to, its topology and states, is the tree's whatever the bundle.
func (p *proposer) treeOf(tree string) (*platform.Platform, error) {
	root, err := p.o.roost.Dir().OpenRoot("platforms/" + tree)
	if err != nil {
		return nil, ErrSets
	}
	defer root.Close()
	bundles, err := listing(root, "bundles", 64)
	if err != nil || len(bundles) == 0 {
		return nil, ErrSets
	}
	return p.o.roost.Platform(tree, strings.TrimSuffix(bundles[0].Name(), ".yaml"))
}

// fitting are the sets a capture of its family may be listed in, as a start holds a capture to its tree: those of a
// controller the tree's topology gives the capture's family, keyed by the image it shows where its family's key reads
// one, and keyed by none where it reads none.
func (p *proposer) fitting() []capSet {
	s := p.o.store
	img, imaged := s.Image()
	keyed := p.o.rules().Key.Image.Pattern != ""
	var out []capSet
	for _, c := range p.o.sets.lists {
		topology := p.doc("platforms/" + c.tree + "/topology.yaml")
		if text(nodeAt(topology, "/controllers/"+redfish.Escape(c.controller)+"/family")) != s.Family() {
			continue
		}
		k := c.set.Key
		if keyed && (k == nil || !imaged || k.Image != platform.Image(img)) || !keyed && k != nil {
			continue
		}
		out = append(out, c)
	}
	return out
}

// modelled says whether each capture the sets of c's tree list shows the system and chassis model own, and one does, and
// the judgement where not. A capture's model, not the image it runs, tells a unit of the tree's from one of a model that
// runs the same image.
func (p *proposer) modelled(c capSet, own [2]string) (bool, string) {
	n := 0
	for _, l := range p.o.sets.lists {
		if l.tree != c.tree {
			continue
		}
		for _, e := range l.set.Captures {
			if e.Sanitized == "" {
				continue
			}
			theirs, ok := p.modelOfListed(e.Sanitized)
			switch {
			case !ok:
				return false, "the capture " + e.Sanitized + ", which the tree lists, cannot be read to hold its model to " +
					"the capture's: mend it, or take it from the set"
			case theirs != own:
				return false, "the capture's family and image fit " + c.file + ", but no capture its tree lists shows " +
					"the capture's system and chassis model"
			}
			n++
		}
	}
	if n > 0 {
		return true, ""
	}
	// A set unlinked is taken for the capture's by its image, its machine made of one; it holds the capture as its
	// primary where each machine it lists shows the capture's model, which tells a unit of the model from another.
	if !slices.ContainsFunc(p.o.unlinked(), func(h held) bool { return h.file == c.file }) {
		return false, "the capture's family and image fit " + c.file + ", but its tree lists no capture to hold its model to"
	}
	if _, keyed := p.o.store.Key(); !keyed {
		return false, "neither the capture nor the set is keyed by an image, so nothing holds the capture to the machine " +
			"but its model: list it first in the set by hand where the machine was made of it"
	}
	for _, e := range c.set.Captures {
		if theirs, ok := p.machineModel(e); !ok || theirs != own {
			return false, "the set's machine " + e.Machine + " shows another system and chassis model than the " +
				"capture's, or none, so the capture is not taken as its primary: check which unit the machine was made of"
		}
	}
	return true, ""
}

// machineModel is the system and chassis model the machine of entry e shows, as switched on as e lists it, and whether
// it could be read: resolved as a start of it alone is.
func (p *proposer) machineModel(e platform.Capture) ([2]string, bool) {
	res, err := admission.Resolve(p.o.roost, admission.Request{Capture: &admission.Capture{Machine: e.Machine, On: e.On}})
	if err != nil {
		return [2]string{}, false
	}
	return modelsOf(res.Store()), true
}

// modelOfListed is the model the capture name a tree lists shows, and whether it can be read.
func (p *proposer) modelOfListed(name string) ([2]string, bool) {
	o := p.other(name, false)
	return o.model, o.read
}

// modelsOf is the system and chassis model a capture shows: those its family's key reads, or else the models its first
// system and chassis give.
func modelsOf(s *importer.Store) [2]string {
	if k, ok := s.Key(); ok && (k.Model != "" || k.Board != "") {
		return [2]string{k.Model, k.Board}
	}
	var out [2]string
	for i, under := range []string{"Systems", "Chassis"} {
		if at := modelOf(s, under); at != "" {
			r, _ := s.Resource(at)
			out[i], _ = textAt(r.Body, "/Model")
		}
	}
	return out
}

// unitPath says whether every segment of a resource path names its part as every unit of a model does.
func unitPath(p string) bool {
	for _, seg := range strings.Split(strings.TrimPrefix(p, "/redfish/v1/"), "/") {
		if !unitFree.MatchString(seg) || slices.ContainsFunc(unitWord.FindAllString(seg, -1), ownWord) {
			return false
		}
	}
	return true
}

// ownWord says whether a word of a path is shaped as an id a unit has of its own: capitals past an acronym's length, as a
// service tag is, or hex digits alone past a short word's, as a serial is.
func ownWord(w string) bool {
	return len(w) > 4 && strings.ToUpper(w) == w || len(w) >= 6 && strings.Trim(w, "abcdefABCDEF") == ""
}

// modelOf is the first of the BMC's resources under /redfish/v1/<under> that gives a model, "" for none.
func modelOf(s *importer.Store, under string) string {
	for _, r := range s.Resources() {
		if r.Defect == "" && ownerOf(r) == string(answerer.BMC) && systemModel.MatchString(r.Path) &&
			strings.HasPrefix(r.Path, "/redfish/v1/"+under+"/") {
			if _, ok := textAt(r.Body, "/Model"); ok {
				return r.Path
			}
		}
	}
	return ""
}
