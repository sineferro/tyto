// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"bytes"
	"cmp"
	"errors"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
)

// The bytes and nodes a file a proposal goes in may hold: a tree's as the tree's loader reads it, a family's as the
// family's loader does; and what a tree's files may hold in all, and every tree of the roost, as a check reads them; and
// the entries of a tree's mapping and the key work of its wide ones, which a hardware file's signals take.
var (
	width, keyWork           = platform.Width(), platform.KeyWork()
	treeBytes, treeNodes     = platform.FileBytes(), platform.FileNodes()
	familyBytes, familyNodes = profile.FileBytes(), profile.FileNodes()
	allBytes, allNodes       = platform.TotalBytes(), platform.TreeNodes()
	roostBytes               = roost.PlatformBytes()
)

// usage is the bytes and nodes the files proposals go in hold, and the trees they lie in, and the bytes of the roost's
// trees in all, with what the run has proposed in them so far: shared by the captures of a run, as one roost takes what
// they all propose.
type usage struct {
	files, trees map[string][2]int
	roost        int            // -1 until counted
	work         map[string]int // the key work of each tree's files as read, by tree
}

// proposed is what the run has proposed, so that no two of its captures propose one thing twice: each value by the file
// and place it goes at, and each list entry by its list too; the signals by their hardware file and name, the hardware
// files whose chassis is proposed, and the measures' rows by their set and place.
type proposed struct {
	at                     map[string]string
	signals, chassis, rows map[string]bool
}

// run is the run's proposed, made where a proposer stands alone.
func (p *proposer) run() *proposed {
	if p.r().proposed == nil {
		p.reads.proposed = &proposed{at: map[string]string{}, signals: map[string]bool{}, chassis: map[string]bool{},
			rows: map[string]bool{}}
	}
	return p.reads.proposed
}

// sized is the bytes and nodes f adds to its file once applied at two spaces to a level, as tyto writes its files: a
// line for each key on the way to its place the file lacks, and its value at the depth of its place, entries added to a
// list one level below the list's key; counted as a reader counts them before it parses.
func (p *proposer) sized(f Fragment) [2]int {
	if f.Create {
		text := Emit(f.Value)
		return [2]int{len(text), yamlread.Most(text)}
	}
	segs := strings.Split(f.At, "/")[1:]
	doc := p.doc(f.File)
	var n [2]int
	for i := 1; i < len(segs); i++ {
		if nodeAt(doc, "/"+strings.Join(segs[:i], "/")) == nil {
			line := Emit(Map{{unescaped(segs[i-1]), Map{{"k", "v"}}}})
			line = line[:bytes.IndexByte(line, '\n')+1]
			n[0] += 2*(i-1) + len(line)
			n[1] += 2
		}
	}
	text, depth := Emit(Map{{unescaped(segs[len(segs)-1]), f.Value}}), len(segs)-1
	if _, list := f.Value.(List); list && !f.Replace {
		if at := nodeAt(doc, f.At); at != nil && at.Kind == yaml.SequenceNode {
			text, depth = Emit(f.Value), len(segs)
		}
	}
	return [2]int{n[0] + len(text) + bytes.Count(text, []byte("\n"))*2*depth, n[1] + yamlread.Most(text)}
}

// treeOfFile is the tree a file of the roost lies in, "platforms/<name>", or "" for a file of no tree.
func treeOfFile(file string) string {
	if parts := strings.SplitN(file, "/", 3); len(parts) == 3 && parts[0] == "platforms" {
		return parts[0] + "/" + parts[1]
	}
	return ""
}

// room says whether fs, applied together, keep each file they go in within its bound, its tree within a tree's, and the
// roost's trees within the bytes a check reads, as they hold with what is proposed so far; where not, the first file
// they would take past one.
func (p *proposer) room(fs ...Fragment) (string, bool) {
	files, trees, all := map[string][2]int{}, map[string][2]int{}, 0
	for _, f := range fs {
		if f.Value == nil || f.File == "" {
			continue
		}
		s := p.sized(f)
		files[f.File] = [2]int{files[f.File][0] + s[0], files[f.File][1] + s[1]}
		if t := treeOfFile(f.File); t != "" {
			trees[t] = [2]int{trees[t][0] + s[0], trees[t][1] + s[1]}
			all += s[0]
		}
	}
	signals := map[string]int{}
	for _, f := range fs {
		if f.Value != nil && path.Base(f.File) == "hardware.yaml" && strings.HasPrefix(f.At, "/signals/") {
			signals[f.File]++
		}
	}
	for _, hw := range slices.Sorted(maps.Keys(signals)) {
		if !p.signalsFit(hw, signals[hw]) {
			return hw, false
		}
	}
	u := p.usage()
	for _, file := range slices.Sorted(maps.Keys(files)) {
		most, nodes := treeBytes, treeNodes
		if treeOfFile(file) == "" {
			most, nodes = familyBytes, familyNodes
		}
		t := treeOfFile(file)
		switch {
		case u.files[file][0]+files[file][0] > most || u.files[file][1]+files[file][1] > nodes:
			return file, false
		case t != "" && (p.treeUsed(t)[0]+trees[t][0] > allBytes || p.treeUsed(t)[1]+trees[t][1] > allNodes):
			return file, false
		case t != "" && p.roostUsed()+all > roostBytes:
			return file, false
		}
	}
	return "", true
}

// take counts f in the file it goes in, its tree and the roost's trees.
func (p *proposer) take(f Fragment) {
	u, s := p.usage(), p.sized(f)
	u.files[f.File] = [2]int{u.files[f.File][0] + s[0], u.files[f.File][1] + s[1]}
	if t := treeOfFile(f.File); t != "" {
		used := p.treeUsed(t)
		u.trees[t] = [2]int{used[0] + s[0], used[1] + s[1]}
		u.roost = p.roostUsed() + s[0]
	}
}

// usage is the run's, made where a proposer stands alone.
func (p *proposer) usage() *usage {
	if p.r().used == nil {
		p.reads.used = &usage{files: map[string][2]int{}, trees: map[string][2]int{}, roost: -1, work: map[string]int{}}
	}
	return p.reads.used
}

// treeUsed is what the files of tree hold in all with what is proposed in them, read once as a tree's loader reads them.
func (p *proposer) treeUsed(tree string) [2]int {
	u := p.usage()
	if used, ok := u.trees[tree]; ok {
		return used
	}
	var used [2]int
	y := platform.Reader()
	err := fs.WalkDir(p.o.roost.Dir().FS(), tree, func(at string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case strings.HasPrefix(d.Name(), ".") && at != tree && d.IsDir():
			return fs.SkipDir
		case d.IsDir() || strings.HasPrefix(d.Name(), ".") || !strings.HasSuffix(at, ".yaml"):
			return nil
		}
		data, err := y.File(p.o.roost.Dir().FS(), at)
		if err != nil {
			return err
		}
		used = [2]int{used[0] + len(data), used[1] + yamlread.Most(data)}
		if doc, err := platform.Parse(y, data); err == nil {
			u.work[tree] += work(doc)
		}
		return nil
	})
	if err != nil {
		p.err = cmp.Or(p.err, ErrSets)
	}
	u.trees[tree] = used
	return used
}

// work is the key work of n's mappings, as a reader tallies it.
func work(n *yaml.Node) int {
	w := 0
	if n.Kind == yaml.MappingNode {
		w = yamlread.Work(len(n.Content) / 2)
	}
	for _, c := range n.Content {
		w += work(c)
	}
	return w
}

// signalsFit says whether the signals fs propose, n in the hardware file hw, leave its signals and the key work of its
// tree within what a tree's loader reads.
func (p *proposer) signalsFit(hw string, n int) bool {
	was, now := 0, 0
	if s := nodeAt(p.doc(hw), "/signals"); s != nil {
		was = len(s.Content) / 2
	}
	if s := nodeAt(p.now(hw), "/signals"); s != nil {
		now = len(s.Content) / 2
	}
	t := treeOfFile(hw)
	p.treeUsed(t)
	held := p.usage().work[t] - yamlread.Work(was) + yamlread.Work(now)
	return now+n <= width && held-yamlread.Work(now)+yamlread.Work(now+n) <= keyWork
}

// roostUsed is the bytes of the roost's trees in all with what is proposed in them, counted once.
func (p *proposer) roostUsed() int {
	u := p.usage()
	if u.roost >= 0 {
		return u.roost
	}
	u.roost = 0
	entries := 0
	err := fs.WalkDir(p.o.roost.Dir().FS(), "platforms", func(at string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entries++; entries > maxRoostEntries {
			return ErrBounds
		}
		if d.Type().IsRegular() && !strings.HasPrefix(d.Name(), ".") {
			fi, err := d.Info()
			if err != nil {
				return err
			}
			u.roost += int(fi.Size())
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		p.err = cmp.Or(p.err, ErrSets)
	}
	return u.roost
}

// maxRoostEntries is the most entries of the roost's trees propose counts the bytes of: as many trees as a roost holds,
// each with as many entries as a tree does.
var maxRoostEntries = 256 * 4096

// over counts f in the one fragment of its class that judges what would take file, its tree or the roost's trees past
// their bound, proposing none of it.
func (p *proposer) over(file string, f Fragment) {
	p.withheld(file, f, "what is counted here would take the file, its tree or the roost's trees past the bound they are "+
		"read within, so none of it is proposed: bind it by hand where there is room")
}

// withheld counts f in the one fragment of its class at file that judges why, proposing none of what it counts.
func (p *proposer) withheld(file string, f Fragment, why string) {
	if p.overs == nil {
		p.overs = map[string]int{}
	}
	key := file + "\x00" + f.Class + "\x00" + why
	if i, ok := p.overs[key]; ok {
		p.out[i].Count += f.Count
		return
	}
	p.overs[key] = len(p.out)
	p.out = append(p.out, Fragment{Class: f.Class, Count: f.Count, File: file, Judgements: []string{why}})
}
