// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"cmp"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/roost"
)

// held is one entry of a set's captures that names the capture, and the set's file.
type held struct {
	file  string
	index int
	entry platform.Capture
	key   *platform.Key // the set's
}

// bound is what the platform trees that name the capture state: where, and the places each binds.
type bound struct {
	names []held
	trees []binding
	// machines are the entries that name a machine, with no capture, which cannot be followed to the capture they were made of.
	machines []held
	// lists are the sets of every tree that list captures, which an untagged capture may be added to.
	lists []capSet
}

// capSet is a set that lists captures: its file, its tree and controller, and what it says.
type capSet struct {
	file, tree, controller string
	set                    platform.ControllerSet
}

// defects are the defects the sets that name the capture declare, by path, in order.
func (b bound) defects() []platform.Defect {
	var out []platform.Defect
	for _, h := range b.names {
		for _, d := range h.entry.Defects {
			if !slices.ContainsFunc(out, func(x platform.Defect) bool { return x.Path == d.Path }) {
				out = append(out, d)
			}
		}
	}
	slices.SortFunc(out, func(a, b platform.Defect) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// faults are the defects the sets name the capture declare, by path, as the importer takes them.
func (b bound) faults() map[string]redfish.Fault {
	var out map[string]redfish.Fault
	for _, h := range b.names {
		for _, d := range h.entry.Defects {
			if out == nil {
				out = map[string]redfish.Fault{}
			}
			out[d.Path] = d.Breaks
		}
	}
	return out
}

// binding is one platform tree that names the capture: the first set file that names it, and every place a set of the
// tree binds.
type binding struct {
	named held
	rows  []platform.StatedRow // the rows of the sets of the tree
}

// places are the places the rows of b bind over rs, as a binding reads them.
func (b binding) places(rs []generate.Resource) map[string]bool { return generate.Bound(rs, b.rows) }

// measureSet is the set of named's tree that binds a measure controller owner answers, named being the entry that lists
// the capture in the BMC's set: that set for the BMC's, else the set of the relay's level, as the entry or else the
// capture shows it, since the relay serves what it answers by its own set; the relay's directory where that level is no
// id a set can be named by.
func measureSet(named held, owner string, shown map[string]string) string {
	if owner == string(answerer.BMC) {
		return named.file
	}
	tree := treeOfFile(named.file) + "/"
	level := cmp.Or(named.entry.Levels[owner], shown[owner])
	if !capdir.ValidFamily(level) {
		return tree + "controllers/" + owner
	}
	return tree + "controllers/" + owner + "/" + level + ".yaml"
}

// setsNaming reads the controller sets of the roost's platform trees, a tree whose sets name the capture giving the places
// its sets state.
func setsNaming(r *roost.Roost, capture string) (bound, error) {
	var b bound
	root := r.Dir()
	y := platform.Reader()
	trees, err := listing(root, "platforms", 256)
	if err != nil {
		return b, err
	}
	for _, tree := range trees {
		if err := b.readTree(root, y, tree.Name(), capture); err != nil {
			return b, err
		}
	}
	return b, nil
}

// readTree reads the sets of tree into b. What it has read of them stays in b where one does not read.
func (b *bound) readTree(root *os.Root, y *yamlread.Reader, tree, capture string) error {
	var named []held
	var stated []platform.StatedRow
	bySet := map[string][]platform.StatedRow{}
	controllers, err := listing(root, "platforms/"+tree+"/controllers", 64)
	if err != nil {
		return err
	}
	for _, c := range controllers {
		levels, err := listing(root, "platforms/"+tree+"/controllers/"+c.Name(), 64)
		if err != nil {
			return err
		}
		for _, l := range levels {
			at := "platforms/" + tree + "/controllers/" + c.Name() + "/" + l.Name()
			set, err := decoded[platform.ControllerSet](root, y, at)
			if err != nil {
				return err
			}
			named = append(named, b.note(set, at, tree, c.Name(), capture)...)
			stated = append(stated, set.Stated...)
			bySet[at] = set.Stated
		}
	}
	if len(named) == 0 {
		return nil
	}
	b.names = append(b.names, named...)
	rows, found, err := startRows(root, y, tree, named[0], bySet)
	if err != nil {
		return err
	}
	if !found {
		rows = stated
	}
	b.trees = append(b.trees, binding{named: named[0], rows: rows})
	return nil
}

// note keeps what the set at, the one of the controller of tree, lists in b, and gives the entries that name the capture.
func (b *bound) note(set platform.ControllerSet, at, tree, controller, capture string) []held {
	if len(set.Captures) > 0 {
		b.lists = append(b.lists, capSet{at, tree, controller, set})
	}
	// A machine stands for the capture it was made of only in a set that lists no capture beside it.
	lists := slices.ContainsFunc(set.Captures, func(e platform.Capture) bool { return e.Sanitized != "" })
	var named []held
	for i, e := range set.Captures {
		switch {
		case e.Sanitized == capture:
			named = append(named, held{at, i, e, set.Key})
		case e.Machine != "" && !lists:
			b.machines = append(b.machines, held{at, i, e, set.Key})
		}
	}
	return named
}

// decoded is the file of the roost at, read and decoded as the platform reader reads a tree's: ErrSets where it does not.
func decoded[T any](root *os.Root, y *yamlread.Reader, at string) (T, error) {
	var v T
	data, err := y.File(root.FS(), at)
	var doc *yaml.Node
	if err == nil {
		doc, err = platform.Parse(y, data)
	}
	if err == nil {
		err = yamlread.Decode(doc, &v)
	}
	if err != nil {
		return v, ErrSets
	}
	return v, nil
}

// startRows are the rows of the sets of the bundle a check starts the entry named on, and whether one does.
func startRows(root *os.Root, y *yamlread.Reader, tree string, named held,
	bySet map[string][]platform.StatedRow) ([]platform.StatedRow, bool, error) {
	sub, err := root.OpenRoot("platforms/" + tree)
	if err != nil {
		return nil, false, ErrSets
	}
	defer sub.Close()
	holder := path.Base(path.Dir(named.file)) + "/" + strings.TrimSuffix(path.Base(named.file), ".yaml")
	// A tree that does not load binds as its sets state; roost check says why it does not.
	name, _ := roost.Starting(sub.FS(), holder, named.entry)
	if name == "" {
		return nil, false, nil
	}
	bundle, err := decoded[platform.Bundle](root, y, "platforms/"+tree+"/bundles/"+name+".yaml")
	if err != nil {
		return nil, false, err
	}
	var rows []platform.StatedRow
	for _, c := range slices.Sorted(maps.Keys(bundle.Controllers)) {
		rows = append(rows, bySet["platforms/"+tree+"/controllers/"+c+"/"+bundle.Controllers[c]+".yaml"]...)
	}
	return rows, true, nil
}

// listing is the entries of dir, a directory the roost may not hold, by name, at most most of them, those of dotfiles
// left out.
func listing(root *os.Root, dir string, most int) ([]fs.DirEntry, error) {
	d, err := root.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrSets
	}
	defer d.Close()
	es, err := entries(d)
	if errors.Is(err, ErrBounds) {
		return nil, err
	}
	if err != nil {
		return nil, ErrSets
	}
	es = slices.DeleteFunc(es, func(e fs.DirEntry) bool { return strings.HasPrefix(e.Name(), ".") })
	if len(es) > most {
		return nil, ErrBounds
	}
	for _, e := range es {
		if !capdir.ValidFamily(strings.TrimSuffix(e.Name(), ".yaml")) {
			return nil, ErrSets
		}
	}
	slices.SortFunc(es, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return es, nil
}
