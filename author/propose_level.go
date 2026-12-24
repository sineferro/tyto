// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/answerer"
)

// levelSet proposes the capture into the one tree whose captures each show its model, where the tree's BMC has no set at
// the level the capture's image gives, as a further level set: the set, keyed by the image and listing the capture, the
// level in the topology, and a bundle at it, each relay at the level the capture shows. It is never proposed into a tree
// whose captures, or machines, show another model. It says false where no tree shows the capture's model.
func (p *proposer) levelSet(judge func(string) Fragment) (Fragment, bool) {
	own := modelsOf(p.o.store)
	img, imaged := p.o.store.Image()
	if own == ([2]string{}) || !imaged || p.o.rules().Key.Image.Pattern == "" {
		return Fragment{}, false
	}
	trees := p.modelTrees(own)
	switch {
	case len(trees) == 0:
		return Fragment{}, false
	case len(trees) > 1:
		return judge("the trees " + strings.Join(trees, ", ") + " show the capture's model, and none holds a set at its " +
			"level: list it in the tree of its own platform by hand"), true
	case !capdir.ValidFamily(img.Version):
		return judge("the capture's image gives a level that is no id a set can be named by: list it by hand"), true
	}
	tree, level := trees[0], img.Version
	root := "platforms/" + tree + "/"
	file := root + "controllers/bmc/" + level + ".yaml"
	if _, ok := p.run().at[file+"\x00"]; ok {
		return judge("another capture of the run proposes the level set: propose again once it is in"), true
	}
	if p.now(file) != nil {
		return judge("the tree holds a set at the capture's level keyed by another image: list the capture by hand"), true
	}
	sh, e, why := p.levelEntry(tree, level)
	if why != "" {
		return judge(why), true
	}
	f := Fragment{File: file, Create: true, Value: sh.set(setOf{"bmc", level}, p.o.name)}
	with := p.levelWith(root, level, sh)
	if why := p.startsOn(tree, "bmc/"+level, e, append([]Fragment{f}, with...)...); why != "" {
		return judge(why), true
	}
	p.placedWith, p.entryOf = with, &e
	return f, true
}

// modelTrees are the trees whose captures each show the model own, in name order, of those that give the capture's family
// to the BMC.
func (p *proposer) modelTrees(own [2]string) []string {
	var trees []string
	for _, c := range p.o.sets.lists {
		topology := p.doc("platforms/" + c.tree + "/topology.yaml")
		if c.controller != string(answerer.BMC) || slices.Contains(trees, c.tree) ||
			text(nodeAt(topology, "/controllers/bmc/family")) != p.o.store.Family() || !p.showsModel(c.tree, own) {
			continue
		}
		trees = append(trees, c.tree)
	}
	slices.Sort(trees)
	return trees
}

// levelEntry is the shape of the capture and its entry in a set of tree at level, where the tree would take the entry; else
// why not.
func (p *proposer) levelEntry(tree, level string) (*shape, platform.Capture, string) {
	root := "platforms/" + tree + "/"
	pl, err := p.treeOf(tree)
	if err != nil {
		return nil, platform.Capture{}, "the tree of the capture's model does not load: roost check says why"
	}
	sh, err := shapeOf(p.o, Request{Platform: tree})
	if err != nil {
		return nil, platform.Capture{}, "the capture does not read as a set's entry: list it once its other gaps are closed"
	}
	sh.signals, sh.off = nil, admission.HostOff(pl, p.o.store)
	if !sh.declaring(p.o.rep.Undeclared) {
		return nil, platform.Capture{}, undeclarable
	}
	for _, r := range sh.relays {
		if _, held := pl.Topology.Controllers[r.id]; !held || p.now(root+"controllers/"+r.id+"/"+r.level+".yaml") == nil {
			return nil, platform.Capture{}, "the capture shows the relay " + r.id + " at a level the tree holds no set of: " +
				"list it by hand"
		}
	}
	e := sh.entry(p.o.name)
	if err := pl.CheckCaptures("bmc", "bmc/"+level, []platform.Capture{e}); err != nil {
		return nil, platform.Capture{}, "the tree refuses the entry: " + err.Error()
	}
	return sh, e, ""
}

// levelWith are the fragments that go with a level set: the level in the topology, and a bundle at it.
func (p *proposer) levelWith(root, level string, sh *shape) []Fragment {
	name := ""
	for i := 1; name == ""; i++ {
		if b := fmt.Sprintf("b%d", i); p.now(root+"bundles/"+b+".yaml") == nil {
			name = b
		}
	}
	return []Fragment{
		{File: root + "topology.yaml", At: "/controllers/bmc/levels", Value: List{level}},
		// A firmware's version is the capture's own text, which a proposal does not print.
		{File: root + "bundles/" + name + ".yaml", Create: true, Value: slices.DeleteFunc(sh.bundle(), func(m Member) bool {
			return m.Key == "components"
		}), Judgements: []string{"state the bundle's components by hand: the version each firmware's slot holds at this " +
			"level, for a node to follow its firmware to the bundle"}},
	}
}

// showsModel says whether every capture and machine the sets of tree list shows the system and chassis model own, and
// one does.
func (p *proposer) showsModel(tree string, own [2]string) bool {
	n := 0
	for _, l := range p.o.sets.lists {
		if l.tree != tree {
			continue
		}
		for _, e := range l.set.Captures {
			var theirs [2]string
			var ok bool
			if e.Sanitized != "" {
				theirs, ok = p.modelOfListed(e.Sanitized)
			} else {
				theirs, ok = p.machineModel(e)
			}
			if !ok || theirs != own {
				return false
			}
			n++
		}
	}
	return n > 0
}
