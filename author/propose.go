// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/serve"
)

// Fragment is the YAML that would close a gap, or the part of it a file of the roost can say, at one place of one file.
// Value is nil where nothing can be stated: the judgements say why, and the capabilities named are what it waits on.
type Fragment struct {
	Class string
	Count int
	File  string
	// At is the JSON Pointer in File that Value goes at: a key added, or a list's entries appended to the list there.
	// Replace says that Value replaces what is there; Create that File is new and Value is the whole of it.
	At              string
	Replace, Create bool
	Value           any
	Judgements      []string
	Needs           []string
	// Then is a command to run once the fragment is in, for the capture to be read as the fragment says.
	Then string
}

// Proposals are what would close the gaps of one capture, in the order of the files they go in. More counts the gaps
// past the bound on a listing, which are not proposed.
type Proposals struct {
	Capture   string
	Fragments []Fragment
	More      int
}

// Propose is the fragments that would close the gaps Find lists of the capture req names, or of every sanitized capture
// of the roost when it names none. It writes nothing. Of the capture it prints resource paths, a broken body's query, a
// gauge's reading, a relay's level, collection type names, header names and the unauthorised answer's member names, as
// the docs list them; every other text is a form or blank, so that what the sanitizer missed has few ways through.
func Propose(req Request) ([]Proposals, error) {
	rs := &reads{verified: map[string]bool{}, others: map[string]other{}}
	defer func() {
		if rs.roost != nil {
			rs.roost.Close()
		}
	}()
	return each(req, func(r Request) (Proposals, error) {
		o, err := open(r, true, rs.verified)
		if err != nil {
			return Proposals{}, err
		}
		defer o.close()
		// Its relays' texts are read from the store open, which reading them for another capture would open again.
		if _, ok := rs.others[o.name]; !ok {
			rs.others[o.name] = other{true, o.store.Family(), modelsOf(o.store), relayTexts(o.store,
				o.table.Rules[o.store.Family()])}
		}
		return proposalsOf(o, rs)
	}, func(name, why string) Proposals {
		return Proposals{Capture: name, Fragments: []Fragment{{Class: Refused, Count: 1, Judgements: []string{why}}}}
	})
}

// The bounds and forms of what a proposal holds: a text the capture holds is printed only where it has a form tyto
// knows, so that what the sanitizer missed has no way through but those forms.
const (
	maxAnswerBody  = 4 << 10
	maxHead        = 64 // the headers of an error head
	maxRegistry    = 64
	versionPattern = `(?P<version>` + levelWord + `)`
)

var (
	registryID  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*(\.[0-9]+){2,3}\.[A-Za-z][A-Za-z0-9]*$`)
	registryPre = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*(\.[0-9]+){2,3}\.$`)
	odataType   = regexp.MustCompile(`^#[A-Za-z][A-Za-z0-9]*(\.v[0-9]+_[0-9]+_[0-9]+)?\.[A-Za-z][A-Za-z0-9]*$`)
	headerToken = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,64}$")
	authScheme  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,31}`)
	versionTok  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	systemModel = regexp.MustCompile(`^/redfish/v1/(Systems|Chassis)/[^/]+$`)
	// unitFree is a segment of a resource path that may name a part the way every unit of a model does, such as 1,
	// Self, BMC or System.Embedded.1: words, and an index of one digit, or a number of two. A host's name, such as
	// node-07, takes more digits; unitWord holds each word to what a unit's own id is not.
	unitFree = regexp.MustCompile(`^([A-Za-z]+([._-][A-Za-z]+)*([._-]?[0-9])?|[0-9]{1,2})$`)
	unitWord = regexp.MustCompile(`[A-Za-z]+`)
	// headerForms are the headers whose values are forms, each by the shape its value must have to be proposed.
	headerForms = map[string]*regexp.Regexp{
		"content-type":           regexp.MustCompile(`^(?i)[a-z]+/[a-z0-9.+-]+(; ?charset=[a-z0-9-]+)?$`),
		"odata-version":          regexp.MustCompile(`^[0-9]\.[0-9]{1,2}$`),
		"cache-control":          regexp.MustCompile(`^[a-z0-9=, -]{1,64}$`),
		"pragma":                 regexp.MustCompile(`^no-cache$`),
		"x-frame-options":        regexp.MustCompile(`^(?i)(deny|sameorigin)$`),
		"x-content-type-options": regexp.MustCompile(`^nosniff$`),
		"connection":             regexp.MustCompile(`^(?i)(close|keep-alive)$`),
	}
	severities = map[string]bool{"OK": true, "Warning": true, "Critical": true}
)

// proposer makes the fragments of one capture, reading each file of the roost it proposes into once.
type proposer struct {
	o       *opened
	y       *yamlread.Reader
	docs    map[string]*yaml.Node
	family  string // the family file the family's fragments go in
	created bool   // whether the family file's creation, or the tag that reads the capture as it, is proposed
	// staged says the capture is read as a baseline while the family file it is proposed is there: what the file
	// states is the capture's, waiting on the tag, so nothing is proposed in it but that.
	staged  bool
	profile profile.Profile
	rs      []generate.Resource           // the capture's answers as the generator reads them, read once
	qs      map[string]*generate.Quantity // the capture's measures by id, read once
	// undeclared is the index in the report of each broken answer's declaration, by its path as a gap shows it.
	undeclared map[string]int
	reads      *reads            // what the run has read of the roost's captures, shared by its captures
	measures   int               // the measures listed, which a capture no set names is judged on at once
	placed     *Fragment         // the capture's untagged proposal, made once
	entryOf    *platform.Capture // the entry it lists the capture as, where it lists it
	placedWith []Fragment        // what goes with it: the level and the bundle of a level set
	// listedAs is the entry the untagged proposal lists the capture as, once it is proposed: the set it goes in binds the
	// capture's measures from then on.
	listedAs *held
	sibling  map[string]map[string]bool // the places the rows of a pattern of a set bind over the capture, by its file
	// overs is the fragment that counts what is not proposed for a judgement, by file, class and judgement.
	overs map[string]int
	holed map[string]int // the room the rows of a pattern leave each bundle, by its file, over the capture
	out   []Fragment
	err   error
}

func proposalsOf(o *opened, rs *reads) (Proposals, error) {
	img, _ := o.store.Image()
	p := &proposer{o: o, y: platform.Reader(), docs: map[string]*yaml.Node{}, family: "families/" + o.store.Family() + ".yaml",
		reads: rs}
	p.profile, _ = o.table.Select(profile.Key{Family: o.store.Family(), Line: img.Line, Channel: img.Channel,
		Version: img.Version})
	// A baseline is tyto's own: what a capture read as one shows goes in a family of the roost's, named for the capture,
	// which is an id no capture value shapes.
	if o.table.Origins[o.store.Family()] == profile.Embedded {
		p.family = "families/" + o.name + ".yaml"
	}
	gaps := listed(o)
	for _, g := range gaps.Gaps {
		if g.Class == Quantity {
			p.measures++
		}
	}
	// The capture is listed first, so that the set it goes in binds its measures.
	for _, g := range gaps.Gaps {
		if g.Class == Untagged {
			p.propose(g)
		}
	}
	for _, g := range gaps.Gaps {
		if g.Class != Untagged {
			p.propose(g)
		}
	}
	// A fragment that goes in no file judges what waits on the others, so it comes after them.
	slices.SortStableFunc(p.out, func(a, b Fragment) int {
		if (a.File == "") != (b.File == "") {
			return cmp.Compare(len(b.File), len(a.File))
		}
		return strings.Compare(a.File, b.File)
	})
	return Proposals{Capture: o.name, Fragments: p.out, More: gaps.More}, p.err
}

func (p *proposer) propose(g Gap) {
	switch g.Class {
	case AnswerForm:
		if strings.HasSuffix(g.Pointer, "/errors/notFound") {
			p.notFound(g)
		} else {
			p.unauthorized(g)
		}
	case HeaderOrder:
		p.headerOrder(g)
	case ETagForm:
		p.etag(g)
	case ErrorForm:
		p.errorForm(g)
	case Quantity:
		p.quantity(g)
	case State:
		p.states(g)
	case Level:
		p.level(g)
	case Fingerprint:
		p.fingerprint(g)
	case ImageKey:
		p.imageKey(g)
	case Unkeyed:
		p.unkeyed(g)
	case Untagged:
		p.untagged(g)
	case Unlinked:
		why := "the set lists a machine and no capture, so roost compare holds what it binds to the machine, not to a " +
			"capture: "
		switch f := p.placing(); {
		case f.Value != nil && f.File == g.File:
			why += "list the capture first in it, as the capture's untagged proposal says"
		case f.Value != nil:
			why += "the capture's untagged proposal lists it in " + f.File + " instead"
		default:
			why += "the capture is not proposed as its primary, as " + f.Judgements[0]
		}
		p.put(Fragment{Class: g.Class, Count: g.Count, File: g.File, At: g.Pointer, Judgements: []string{why}})
	case PageSize:
		p.pageSize(g)
	case Defect:
		p.defect(g)
	}
}

// defect proposes the declaration of a broken body in the set entry that names the capture. Its path is the capture's
// own name of the resource, which the roost's files name it by. Where no set names the capture, the entry that comes to
// list it carries the declaration.
func (p *proposer) defect(g Gap) {
	if p.undeclared == nil {
		p.undeclared = map[string]int{}
		for i, u := range p.o.rep.Undeclared {
			if _, ok := p.undeclared[shown(u.At)]; !ok {
				p.undeclared[shown(u.At)] = i
			}
		}
	}
	i, found := p.undeclared[g.Pointer]
	f := Fragment{Class: g.Class, Count: g.Count, File: g.File}
	if !found || !roost.DefectPathOK(p.o.rep.Undeclared[i].At) {
		f.Judgements = []string{"the path is none a set can declare as it stands: declare it by hand"}
		p.put(f)
		return
	}
	u := p.o.rep.Undeclared[i]
	for _, h := range p.o.sets.names {
		if h.file == g.File {
			f.At, f.Value = fmt.Sprintf("/captures/%d/defects", h.index), List{Map{{"path", u.At}, {"breaks", string(u.Breaks)}}}
			p.put(f)
			return
		}
	}
	f.Judgements = []string{"no set names the capture: the entry that lists it declares the body, as roost scaffold and " +
		"the proposal of an untagged capture write it"}
	p.put(f)
}

// doc is the file of the roost as read, nil where it is not there.
func (p *proposer) doc(file string) *yaml.Node {
	if n, ok := p.docs[file]; ok {
		return n
	}
	data, err := p.y.File(p.o.roost.Dir().FS(), file)
	var n *yaml.Node
	switch {
	case errors.Is(err, yamlread.ErrMissing):
	case err == nil:
		if n, err = platform.Parse(p.y, data); err != nil {
			p.err = cmp.Or(p.err, ErrSets)
		}
		if _, ok := p.usage().files[file]; !ok {
			p.usage().files[file] = [2]int{len(data), yamlread.Most(data)}
		}
	default:
		p.err = cmp.Or(p.err, ErrSets)
	}
	p.docs[file] = n
	return n
}

// put adds f, as putAll adds it alone.
func (p *proposer) put(f Fragment) { p.putAll(f) }

// putAll adds fs together: a value is dropped where its file states what it goes at already, not as a list it adds to,
// or another capture of the run proposes it, and then none of theirs is proposed, as they go together; where they would
// not all fit, none is, each counted where it would go over. What is proposed counts in the run, and the run holds the
// files as they would be with it applied. It says whether a value is proposed.
func (p *proposer) putAll(fs ...Fragment) bool {
	var kept []Fragment
	lost := false
	for _, f := range fs {
		if p.staged && f.File == p.family {
			continue
		}
		// A judgement replaces nothing: where it holds no value, a fragment says where it is, and an applier writes nothing.
		f.Replace = f.Replace && f.Value != nil
		had := f.Value != nil && f.File != ""
		if had && !f.Create && !f.Replace {
			if n := nodeAt(p.doc(f.File), f.At); n != nil {
				if _, list := f.Value.(List); !list || n.Kind != yaml.SequenceNode {
					f.Value = nil
					f.Judgements = append(f.Judgements,
						"the file states it already, not from a capture or by hand: settle it by hand")
				}
			}
		}
		if f.Value != nil && f.File != "" {
			p.once(&f)
		}
		lost = lost || had && f.Value == nil
		kept = append(kept, f)
	}
	for i := range kept {
		if lost && kept[i].Value != nil {
			kept[i].Value = nil
			kept[i].Judgements = append(kept[i].Judgements, "what goes with it is not proposed, so neither is this: "+
				"propose again once that is settled")
		}
	}
	if file, ok := p.room(kept...); !ok {
		// They close one gap, so it is counted once.
		counted := false
		for _, f := range kept {
			switch {
			case f.Value == nil || f.File == "":
				p.out = append(p.out, f)
			case !counted:
				p.over(file, f)
				counted = true
			}
		}
		return false
	}
	taken := false
	for _, f := range kept {
		if f.Value != nil && f.File != "" {
			p.take(f)
			p.record(f)
			p.apply(f)
			taken = true
		}
		p.out = append(p.out, f)
	}
	return taken
}

// once keeps f from proposing what another capture of the run proposes: entries of a list it proposes already are
// dropped, and a value at a place it proposes is judged, as the same or as another.
func (p *proposer) once(f *Fragment) {
	key := f.File + "\x00" + f.At
	if l, list := f.Value.(List); list && !f.Create && !f.Replace {
		var kept List
		for _, e := range l {
			if _, seen := p.run().at[key+"\x00"+string(Emit(List{e}))]; !seen {
				kept = append(kept, e)
			}
		}
		if len(kept) > 0 {
			f.Value = kept
			return
		}
		f.Value, f.Judgements = nil, append(f.Judgements, "another capture of the run proposes it: apply that, and the gap "+
			"closes")
		return
	}
	switch was, seen := p.run().at[key]; {
	case !seen:
	case was == string(Emit(Map{{"v", f.Value}})):
		f.Value, f.Judgements = nil, append(f.Judgements, "another capture of the run proposes it: apply that, and the gap "+
			"closes")
	default:
		f.Value, f.Judgements = nil, append(f.Judgements, "another capture of the run proposes another value here: settle "+
			"which by hand, then propose again")
	}
}

// record counts f among what the run proposes, as once reads it.
func (p *proposer) record(f Fragment) {
	key := f.File + "\x00" + f.At
	if l, list := f.Value.(List); list && !f.Create && !f.Replace {
		for _, e := range l {
			p.run().at[key+"\x00"+string(Emit(List{e}))] = ""
		}
		return
	}
	p.run().at[key] = string(Emit(Map{{"v", f.Value}}))
}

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

// unescaped is a segment of a JSON Pointer as the key it names.
func unescaped(seg string) string { return strings.NewReplacer("~1", "/", "~0", "~").Replace(seg) }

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
	return Fragment{Class: g.Class, Count: g.Count, File: p.family, At: at}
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

// valued is v as a family states a value the capture shows.
func valued(v any) Map { return Map{{"value", v}, {"from", string(profile.Capture)}} }

// relayOf is the controller a family's pointer is of.
func relayOf(pointer string) string {
	if rest, ok := strings.CutPrefix(pointer, "/defaults/relays/"); ok {
		id, _, _ := strings.Cut(rest, "/")
		return id
	}
	return string(answerer.BMC)
}

// probed is the answer to the probe id that controller owner gave, nil for none.
func (p *proposer) probed(id capdir.ProbeID, owner string) *importer.Resource {
	return probeOf(p.o.store.Probes(), id, owner)
}

// otherForms is how many of the not-found answers owner gave show a form a family states, other than form.
func otherForms(fails []importer.Resource, owner string, form importer.BodyClass) int {
	n := 0
	for _, r := range fails {
		if r.Status == http.StatusNotFound && ownerOf(r) == owner && statable(r.Form) && r.Form != form {
			n++
		}
	}
	return n
}

// probeOf is the answer owner gave to the probe id, nil where it gave none.
func probeOf(ps []importer.Probe, id capdir.ProbeID, owner string) *importer.Resource {
	for _, pr := range ps {
		if pr.ID == id && pr.Answer != nil && ownerOf(*pr.Answer) == owner {
			return pr.Answer
		}
	}
	return nil
}

func (p *proposer) notFound(g Gap) {
	owner := relayOf(g.Pointer)
	a := p.probed(capdir.ProbeUnknownPath, owner)
	f := p.familyAt(g, g.Pointer)
	if a == nil {
		p.put(f)
		return
	}
	var head *Fragment
	for _, form := range []profile.Form{profile.Page, profile.Empty, profile.Redfish} {
		if generate.FormClass(form) != a.Form {
			continue
		}
		f.Value = valued(form.String())
		own := ownHead(p.o.store.Resources(), owner)
		if v, judged := headOf(generate.General(generate.Headers(a.Headers)), own, form, len(a.Body)); v != nil {
			h := p.familyAt(g, strings.TrimSuffix(g.Pointer, "/notFound")+"/heads/"+form.String())
			h.Value, h.Judgements = valued(v), judged
			head = &h
		}
	}
	if other := otherForms(p.o.store.Failures(), owner, a.Form); other > 0 {
		f.Judgements = append(f.Judgements, fmt.Sprintf("%d not-found answers of the controller show another form", other))
		f.Needs = append(f.Needs, "not-found-by-prefix")
	}
	p.put(f)
	if head != nil {
		p.put(*head)
	}
}

// refusedHead are the headers a family's error head may not hold: those the node frames, and those that name one resource.
var refusedHead = map[string]bool{"transfer-encoding": true, "etag": true, "allow": true, "link": true}

// headOf is the head of a not-found answer in form f as a family states it, from the probe's, and the judgements it
// leaves: none where the probe's names the headers the controller's own head does, in order and typed for the form, as
// the controller serves that head where the family states none.
func headOf(probe, own []wire.Header, f profile.Form, length int) (List, []string) {
	kept := slices.DeleteFunc(slices.Clone(probe), func(h wire.Header) bool { return refusedHead[strings.ToLower(h.Name)] })
	if sameHead(kept, typedHead(own, f)) {
		return nil, nil
	}
	var judged []string
	if len(kept) > maxHead {
		kept = kept[:maxHead]
		judged = append(judged, fmt.Sprintf("the head has over %d headers: the first are proposed", maxHead))
	}
	v, blank := formedHeads(kept, length, nil)
	return v, append(blank, judged...)
}

// typedHead is the controller's own head as it heads an error of form f: its type that of the form, none for an empty
// body.
func typedHead(own []wire.Header, f profile.Form) []wire.Header {
	ct := map[profile.Form]string{profile.Page: "text/html", profile.Redfish: "application/json"}[f]
	out, typed := []wire.Header{}, false
	for _, h := range own {
		switch {
		case !strings.EqualFold(h.Name, "Content-Type"):
			out = append(out, h)
		case f == profile.Page:
			out, typed = append(out, wire.Header{Name: h.Name, Value: ct}), true
		case f == profile.Redfish:
			out, typed = append(out, h), true
		default:
			typed = true
		}
	}
	if !typed && f != profile.Empty {
		out = append(out, wire.Header{Name: "Content-Type", Value: ct})
	}
	return out
}

// sameHead says whether two heads name the same headers in the same order, and the same type: what else a head holds,
// such as a date or a length, differs from one answer to the next.
func sameHead(a, b []wire.Header) bool {
	return slices.EqualFunc(a, b, func(x, y wire.Header) bool {
		return strings.EqualFold(x.Name, y.Name) && (!strings.EqualFold(x.Name, "Content-Type") || x.Value == y.Value)
	})
}

// ownHead is the head of the first JSON answer of rs the controller owner gave, as the controller serves it.
func ownHead(rs []importer.Resource, owner string) []wire.Header {
	for _, r := range rs {
		if ownerOf(r) == owner && strings.HasPrefix(strings.ToLower(header(r.Headers, "Content-Type")), "application/json") {
			return generate.General(generate.Headers(r.Headers))
		}
	}
	return nil
}

func (p *proposer) unauthorized(g Gap) {
	f := p.familyAt(g, g.Pointer)
	switch a := p.probed(capdir.ProbeNoCredentials, string(answerer.BMC)); {
	case a != nil && a.Defect != "":
		f.Judgements = []string{"the answer's body is broken (" + string(a.Defect) + "), so it has no form to propose: " +
			"write the answer by hand"}
	case a != nil:
		body, notes := formedBody(a.Body)
		heads, blank := formedHeads(generate.General(generate.Headers(a.Headers)), len(body), nil)
		ans := Map{{"status", a.Status}}
		if len(heads) > 0 {
			ans = append(ans, Member{"headers", heads})
		}
		if body != "" {
			ans = append(ans, Member{"body", body})
		}
		f.Value, f.Judgements = valued(ans), slices.Concat(notes, blank)
	}
	p.put(f)
}

// headerOrder replaces the headers the family states of the unauthorised answer with the capture's, in its order, each
// keeping the value the family states for it.
func (p *proposer) headerOrder(g Gap) {
	a := p.probed(capdir.ProbeNoCredentials, string(answerer.BMC))
	at := "/defaults/sessions/unauthorized/value/headers"
	if i := p.imageEntry(); i >= 0 && nodeAt(p.doc(p.family), fmt.Sprintf("/images/%d/profile/sessions/unauthorized", i)) != nil {
		at = fmt.Sprintf("/images/%d/profile/sessions/unauthorized/value/headers", i)
	}
	f := p.familyAt(g, at)
	f.Replace = true
	if a != nil {
		heads, blank := formedHeads(generate.General(generate.Headers(a.Headers)), len(p.profile.Sessions.Unauthorized.V.Body),
			p.profile.Sessions.Unauthorized.V.Headers)
		f.Value = heads
		f.Judgements = append([]string{"replaces the headers the family states, in the order the capture shows them"}, blank...)
	}
	p.put(f)
}

// imageEntry is the index of the family's image entry for the capture's image, -1 for none.
func (p *proposer) imageEntry() int {
	img, ok := p.o.store.Image()
	n := nodeAt(p.doc(p.family), "/images")
	if !ok || n == nil || n.Kind != yaml.SequenceNode {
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

func (p *proposer) etag(g Gap) {
	owner := relayOf(g.Pointer)
	var rs []importer.Resource
	for _, r := range p.o.store.Resources() {
		if ownerOf(r) == owner {
			rs = append(rs, r)
		}
	}
	f := p.familyAt(g, g.Pointer)
	var v Map
	v, f.Judgements, f.Needs = etagForm(rs)
	if v != nil {
		f.Value = valued(v)
	}
	p.put(f)
}

// etagForm is the form of the hex ETags of rs as a family states it, with the judgements and capabilities it leaves:
// the most common count of digits, upper case where no tag has a lower-case digit, and a digest of the body, or of the
// path and body, where most tags of that count tested are one. Most, since a body the sanitizer rewrote is not the one
// its tag was made of; not one, since one tag may be a digest by chance.
func etagForm(rs []importer.Resource) (Map, []string, []string) {
	digits, bodies, paths, tested := map[int]int{}, map[int]int{}, map[int]int{}, map[int]int{}
	var lower, upper, weak, unquoted bool
	repeats, asHead := 0, 0 // the bodies that repeat their tag, and those of them that repeat it as the head gives it
	for _, r := range rs {
		tag := header(r.Headers, "ETag")
		m := hexTag.FindStringSubmatch(tag)
		if m == nil {
			continue
		}
		n := len(m[2])
		digits[n]++
		lower = lower || strings.ContainsAny(m[2], "abcdef")
		upper = upper || strings.ContainsAny(m[2], "ABCDEF")
		weak = weak || m[1] != ""
		unquoted = unquoted || !strings.Contains(tag, `"`)
		if r.Defect != "" || len(r.Body) == 0 {
			continue
		}
		if t, ok := textAt(r.Body, "/@odata.etag"); ok {
			repeats++
			if t == tag {
				asHead++
			}
		}
		want := `"` + strings.ToLower(m[2]) + `"`
		tested[n]++
		byBody := (profile.ETag{Digits: n}).Tag(nil, r.Path, "", nil, r.Body)
		if byBody == want || `"`+(&roost.ETag{Digits: n}).Digest(r.Path, r.Body)+`"` == want {
			bodies[n]++
		}
		if `"`+(&roost.ETag{Digits: n, WithPath: true}).Digest(r.Path, r.Body)+`"` == want {
			paths[n]++
		}
	}
	if len(digits) == 0 {
		return nil, []string{"no tag is hex digits: say how the controller tags its bodies"}, nil
	}
	var judged, needs []string
	n := 0
	for d, c := range digits {
		if c > digits[n] || c == digits[n] && d < n {
			n = d
		}
	}
	if len(digits) > 1 {
		judged = append(judged, fmt.Sprintf("the tags have %d counts of digits: the most common is proposed", len(digits)))
	}
	v := Map{{"digits", n}}
	if upper && !lower {
		v = append(v, Member{"upper", true})
	}
	switch t := tested[n]; {
	case bodies[n]*2 > t:
		judged = append(judged, missed(t-bodies[n], t, n, "their body")...)
	case paths[n]*2 > t:
		judged = append(judged, missed(t-paths[n], t, n, "their path and body")...)
		needs = append(needs, "etag-with-path")
	case t == 0:
		v = append(v, Member{"seeded", true})
		judged = append(judged, fmt.Sprintf("no tag of %d digits has a body to test it by: they are taken as drawn from "+
			"the controller's seed", n))
	default:
		v = append(v, Member{"seeded", true})
		judged = append(judged, fmt.Sprintf("of %d tags of %d digits, %d are a digest of their body and %d of their path "+
			"and body: they are drawn from the controller's seed", t, n, bodies[n], paths[n]))
	}
	switch {
	case repeats > 0 && asHead == repeats:
		v = append(v, Member{"inBody", "header"})
	case repeats > 0:
		judged = append(judged, fmt.Sprintf("%d of %d bodies repeat their tag in another form than the head's: say how "+
			"the controller writes it", repeats-asHead, repeats))
	}
	for _, c := range []struct {
		on   bool
		name string
	}{{weak, "etag-weak"}, {unquoted, "etag-unquoted"}} {
		if c.on {
			needs = append(needs, c.name)
		}
	}
	return v, judged, needs
}

func (p *proposer) errorForm(g Gap) {
	owner := relayOf(g.Pointer)
	var codes, ids []string
	votes := map[string]int{}
	for _, r := range p.o.store.Failures() {
		if r.Form != importer.FormRedfish || ownerOf(r) != owner {
			continue
		}
		m, _ := object(r.Body)
		e, _ := memberOf(m, "error").(Map)
		code, _ := memberOf(e, "code").(string)
		var mine []string
		infos, _ := memberOf(e, "@Message.ExtendedInfo").(List)
		for _, x := range infos {
			if x, ok := x.(Map); ok {
				if id, ok := memberOf(x, "MessageId").(string); ok {
					mine = append(mine, id)
				}
			}
		}
		if code != "" {
			codes = append(codes, code)
		}
		ids = append(ids, mine...)
		if env := envelopeOf(code, mine); env != "" {
			votes[env]++
		}
	}
	f := p.familyAt(g, g.Pointer)
	switch path.Base(g.Pointer) {
	case "envelope":
		if len(votes) == 1 {
			for env := range votes {
				f.Value = valued(env)
			}
		} else {
			f.Judgements = []string{"the error bodies are of no one envelope the family writes"}
			f.Needs = []string{"error-envelope"}
		}
	case "code":
		f.Value, f.Judgements = prefixed(codes, "codes")
	case "messageId":
		f.Value, f.Judgements = prefixed(ids, "message ids")
	}
	p.put(f)
}

// missed is the judgement on the k of t tags of n digits that are no digest of what the most are, none where all are.
func missed(k, t, n int, of string) []string {
	if k == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%d of %d tags of %d digits are no digest of %s, as the most are: a body the sanitizer "+
		"rewrote is one", k, t, n, of)}
}

// envelopeOf is the envelope of an error body with the code and message ids given, "" where it could be either or
// neither: wrapped is a general error around one message of another id, direct the message's own code.
func envelopeOf(code string, ids []string) string {
	last := func(s string) string { return s[strings.LastIndex(s, ".")+1:] }
	switch {
	case len(ids) == 0 || code == "":
		return ""
	case last(code) == last(ids[0]):
		if len(ids) == 1 && last(code) == "GeneralError" {
			return ""
		}
		return profile.Direct.String()
	case last(code) == "GeneralError" && len(ids) == 1:
		return profile.Wrapped.String()
	}
	return ""
}

// prefixed is the registry prefix that every one of names follows, valued, or a judgement where they follow none.
func prefixed(names []string, what string) (any, []string) {
	pre := ""
	for i, n := range names {
		if i == 0 {
			pre = n
		}
		for !strings.HasPrefix(n, pre) {
			pre = pre[:len(pre)-1]
		}
	}
	pre = pre[:strings.LastIndex(pre, ".")+1]
	if len(pre) > maxRegistry || !registryPre.MatchString(pre) {
		return nil, []string{"the " + what + " follow no one registry prefix"}
	}
	return valued(pre), nil
}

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
	case number.MatchString(q.Value):
		sig.Value = Map{{"from", q.Value}}
	default:
		sig.Judgements = []string{"the reading is no number a signal can hold: say what it shows"}
		p.put(sig)
		return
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
	for _, r := range p.o.store.Resources() {
		if r.Path == path {
			owner = ownerOf(r)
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

// fingerprint proposes the marks that name the BMC as the answerer of the most of the answers that name none, as the
// importer reads marks, where the family states none: a second controller and its marks are the characteriser's call.
func (p *proposer) fingerprint(g Gap) {
	f := p.familyAt(g, "/fingerprint/controllers/bmc")
	if len(p.o.table.Rules[p.o.store.Family()].Fingerprint.Controllers) > 0 {
		f.Judgements = []string{"answers name no controller by the marks the family states: say whose they are"}
		p.put(f)
		return
	}
	var heads [][]answerer.Header
	for _, r := range slices.Concat(p.o.store.Resources(), p.o.store.Queries()) {
		if r.Status/100 == 2 && r.Controller == answerer.Unknown {
			heads = append(heads, r.Headers)
		}
	}
	f.Value, f.Judgements = fingerprintOf(heads)
	p.put(f)
}

// fingerprintOf is the BMC's marks as a family states them, by marksOf, with the judgements they leave: none where no
// mark names an answer, and the count of answers they name no controller of.
func fingerprintOf(heads [][]answerer.Header) (any, []string) {
	best, named := marksOf(heads)
	if named == 0 {
		return nil, []string{"the answers share no mark: name their controllers and the marks of each"}
	}
	var judged []string
	if named < len(heads) {
		judged = []string{fmt.Sprintf("%d answers keep no controller by these marks: say whose they are", len(heads)-named)}
	}
	v := Map{}
	if best.ETag != nil {
		v = append(v, Member{"etag", *best.ETag})
	}
	if best.Bare {
		v = append(v, Member{"bare", true})
	}
	if best.Charset != nil {
		v = append(v, Member{"charset", *best.Charset})
	}
	if best.Pragma != nil {
		v = append(v, Member{"pragma", *best.Pragma})
	}
	return v, judged
}

// marksOf is the marks that name the BMC as the controller of the most of the answers with heads, the fewest marks of
// those that name as many, and how many they name.
func marksOf(heads [][]answerer.Header) (profile.Marks, int) {
	digits := map[int]bool{}
	for _, h := range heads {
		if m := hexTag.FindStringSubmatch(header(h, "ETag")); m != nil {
			digits[len(m[2])] = true
		}
	}
	best, named := profile.Marks{}, 0
	var tags []*int
	for d := range digits {
		tags = append(tags, &d)
	}
	slices.SortFunc(tags, func(a, b *int) int { return cmp.Compare(*a, *b) })
	for _, tag := range append([]*int{nil}, tags...) {
		for _, bare := range []bool{false, true} {
			for _, charset := range []*bool{nil, ptr(true), ptr(false)} {
				for _, pragma := range []*bool{nil, ptr(true), ptr(false)} {
					m := profile.Marks{ETag: tag, Bare: bare, Charset: charset, Pragma: pragma}
					fp := profile.Fingerprint{Controllers: map[string]profile.Marks{string(answerer.BMC): m}}
					n := 0
					for _, h := range heads {
						if answerer.Answering(fp, h) == answerer.BMC {
							n++
						}
					}
					// Of the marks that name as many, the fewest: a mark that casts no vote names nothing.
					if n > named || n == named && n > 0 && marks(m) < marks(best) {
						best, named = m, n
					}
				}
			}
		}
	}
	return best, named
}

func ptr[T any](v T) *T { return &v }

// marks is how many marks m reads.
func marks(m profile.Marks) int {
	n := 0
	for _, on := range []bool{m.ETag != nil, m.Bare, m.Charset != nil, m.Pragma != nil} {
		if on {
			n++
		}
	}
	return n
}

// imageKey proposes the key rule over the inventory member that names the BMC image, the whole name its version, with
// the model and board a key needs where the family names none, and the key of each set that names the capture.
func (p *proposer) imageKey(g Gap) {
	s := p.o.store
	rules := p.o.table.Rules[s.Family()]
	members := imageMembers(s)
	f := p.familyAt(g, "/key/image")
	if len(members) == 0 {
		p.put(f)
		return
	}
	if len(members) > 1 {
		f.Judgements = append(f.Judgements, fmt.Sprintf("%d inventory members could name the image: the first is proposed",
			len(members)))
	}
	r, _ := s.Resource(members[0])
	version, _ := textAt(r.Body, "/Version")
	if !versionTok.MatchString(version) {
		f.Judgements = append(f.Judgements, "the image's name is no token: write a pattern that cuts its version")
		p.put(f)
		return
	}
	rs := p.roles(g)
	key := []Fragment{f}
	key[0].Value = Map{{"role", rs.role("image", members[0])}, {"pointer", "/Version"}, {"pattern", versionPattern}}
	key[0].Judgements = append(key[0].Judgements, "the pattern takes the whole name as the version: cut a line and "+
		"channel from it where it has them")
	if rules.Key.Model == (profile.Source{}) {
		parts := []struct{ name, under, role string }{{"model", "Systems", "system"}, {"board", "Chassis", "chassis"}}
		for _, part := range parts {
			at := modelOf(s, part.under)
			if at == "" {
				f.Value = nil
				f.Judgements = append(f.Judgements[:len(f.Judgements):len(f.Judgements)],
					"the capture shows no system and chassis model for the key's model and board")
				p.put(f)
				return
			}
			m := p.familyAt(g, "/key/"+part.name)
			m.Value = Map{{"role", rs.role(part.role, at)}, {"pointer", "/Model"}}
			key = append(key, m)
		}
	}
	rs.put(key)
	// A set's key waits on the family's; while the capture is staged, the set's key is the characteriser's to write.
	if len(rs.waiting) > 0 || p.staged {
		return
	}
	for _, h := range p.o.sets.names {
		p.put(Fragment{Class: g.Class, Count: g.Count, File: h.file, At: "/key", Value: Map{{"image", Map{{"version", ""}}}},
			Judgements: []string{"write the version the family's key cuts from the name of the image the capture runs"}})
	}
}

// roleNames names the roles a key's fragments read: the family's own, and those proposed beside them.
type roleNames struct {
	p       *proposer
	g       Gap
	roles   map[string]string
	out     []Fragment // the roles proposed
	waiting []string   // the roles proposed with no path, which the key cannot load without
}

func (p *proposer) roles(g Gap) *roleNames {
	return &roleNames{p: p, g: g, roles: maps.Clone(p.o.table.Rules[p.o.store.Family()].Roles)}
}

// role is the role of the resource at, the family's where it names one, else one proposed by the name want.
func (r *roleNames) role(want, at string) string {
	for _, k := range slices.Sorted(maps.Keys(r.roles)) {
		if r.roles[k] == at {
			return k
		}
	}
	if r.roles == nil {
		r.roles = map[string]string{}
	}
	name := want
	for n := 2; r.roles[name] != ""; n++ {
		name = want + "-" + strconv.Itoa(n)
	}
	r.roles[name] = at
	f := r.p.familyAt(r.g, "/roles/"+name)
	if unitPath(at) {
		f.Value = at
	} else {
		f.Judgements = []string{"the path names the part by an id that may be the unit's own: write the path every " +
			"unit of the model gives it"}
		r.waiting = append(r.waiting, name)
	}
	r.out = append(r.out, f)
	return name
}

// put proposes the roles, then the key's fragments, which hold no value while a role they read has no path.
func (r *roleNames) put(key []Fragment) {
	if len(r.waiting) > 0 {
		for i := range key {
			key[i].Value = nil
			key[i].Judgements = []string{"the family's key reads the roles " + strings.Join(r.waiting, ", ") +
				", which have no path yet: write them, then propose again"}
		}
	}
	for _, x := range slices.Concat(r.out, key) {
		r.p.put(x)
	}
}

// unkeyed proposes the key's rule for a relayed controller that reads its level from the member it answered that names
// it: a pattern that cuts the name, fitted to the names the captures of the family give, in place of the family's that
// does not, or a whole rule where the family has none. Else it says what keeps the key from reading the capture.
func (p *proposer) unkeyed(g Gap) {
	f := p.familyAt(g, g.Pointer)
	var why string
	for _, m := range p.o.unread() {
		if m.at == g.Pointer {
			why = m.why
		}
	}
	id, relay := strings.CutPrefix(g.Pointer, "/key/relays/")
	rules := p.o.table.Rules[p.o.store.Family()]
	rule, ruled := rules.Key.Relays[id]
	switch {
	case relay && ruled && why == uncut:
		f.At, f.Replace = g.Pointer+"/pattern", true
		pattern, judged := fitted(rule.Source, p.relayNames(id, rules.Roles[rule.Role], rule.Pointer))
		if pattern != "" {
			f.Value = pattern
		}
		f.Judgements = []string{judged}
		p.put(f)
		return
	case !relay || ruled:
		f.Judgements = []string{why}
		p.put(f)
		return
	}
	// A key that reads anything reads a model and a board, so a relay's rule waits on them where the family names none.
	if k := rules.Key; (k.Model == profile.Source{} || k.Board == profile.Source{}) &&
		(!p.valued(p.family, "/key/model") || !p.valued(p.family, "/key/board")) {
		f.Judgements = []string{"the family's key names no model and board, which the controller's rule needs beside it: " +
			"write them first"}
		p.put(f)
		return
	}
	members := levelMembers(p.o.store, id)
	if len(members) == 0 {
		f.Judgements = []string{"no member the controller answered names its level: write its rule by hand"}
		p.put(f)
		return
	}
	judged := ""
	for _, m := range members {
		pattern, why := fitted(profile.Source{Role: id, Pointer: m[1]}, p.relayNames(id, m[0], m[1]))
		if pattern == "" {
			judged = cmp.Or(judged, why)
			continue
		}
		rs := p.roles(g)
		f.Value = Map{{"role", rs.role(id, m[0])}, {"pointer", m[1]}, {"pattern", pattern}}
		f.Judgements = []string{why}
		rs.put([]Fragment{f})
		return
	}
	f.Judgements = []string{judged}
	p.put(f)
}

// relayNames are the texts the member at path and pointer gives where relay id answered it: in the capture, and in each
// other capture of the roost of its family that holds it, so that a pattern fitted to them reads them all.
func (p *proposer) relayNames(id, path, pointer string) []string {
	var out []string
	if t, ok := memberText(p.o.store, id, path, pointer); ok {
		out = append(out, t)
	}
	names, err := capturesOf(p.o.req.Roost)
	if err != nil {
		return out
	}
	for _, name := range names {
		if name == p.o.name {
			continue
		}
		if o := p.other(name, true); o.read && o.family == p.o.store.Family() {
			if t, ok := o.texts[memberKey(id, path, pointer)]; ok {
				out = append(out, t)
			}
		}
	}
	return out
}

// valued says whether a fragment with a value is proposed at the pointer at of file.
func (p *proposer) valued(file, at string) bool {
	return slices.ContainsFunc(p.out, func(f Fragment) bool { return f.File == file && f.At == at && f.Value != nil })
}

// levelMembers are the members a relayed controller answered that may name its level, each by its path and pointer, in
// the order a rule is tried over them: its managers' firmware versions, then its inventory members' versions, of those
// that give a text. A member kept in its slashed form alone is found, as the key reads it, and named by its bare path, as
// a role is.
func levelMembers(s *importer.Store, id string) [][2]string {
	var out [][2]string
	for _, want := range []struct {
		path    *regexp.Regexp
		pointer string
	}{{managerPath, "/FirmwareVersion"}, {inventoryPath, "/Version"}} {
		for _, r := range s.Resources() {
			at := strings.TrimSuffix(r.Path, "/")
			if r.Defect != "" || ownerOf(r) != id || !want.path.MatchString(at) {
				continue
			}
			if _, ok := textAt(r.Body, want.pointer); ok && !slices.Contains(out, [2]string{at, want.pointer}) {
				out = append(out, [2]string{at, want.pointer})
			}
		}
	}
	return out
}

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
	if p.placed != nil {
		return *p.placed
	}
	f := Fragment{At: "/captures"}
	p.placed = &f
	judge := func(why string) Fragment {
		f.Judgements = []string{why}
		return f
	}
	sets := p.fitting()
	_, imaged := p.o.store.Image()
	if len(sets) == 0 && !imaged && p.o.table.Rules[p.o.store.Family()].Key.Image.Pattern != "" {
		return judge("the family's key does not read the capture's image, which a set is keyed by: close its unkeyed gap, then " +
			"propose again")
	}
	if len(sets) == 0 {
		if l, ok := p.levelSet(judge); ok {
			f = l
			return f
		}
		return judge("no set that lists captures fits the capture's family and image: scaffold a tree from it, or list it in a " +
			"set by hand")
	}
	own := modelsOf(p.o.store)
	if own == ([2]string{}) {
		return judge("the capture shows no system or chassis model to hold to the captures of a tree")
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
			f = l
			return f
		}
		return judge(why)
	case len(placed) > 1:
		var files []string
		for _, c := range placed {
			files = append(files, c.file)
		}
		return judge("the sets " + strings.Join(files, ", ") + " fit the capture and show its model: add it to the tree of " +
			"its own platform")
	}
	c := placed[0]
	f.File = c.file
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
	for _, u := range p.o.rep.Undeclared {
		if !roost.DefectPathOK(u.At) {
			return judge("a body the capture breaks is at a path no set can declare as it stands: declare it by hand")
		}
		sh.defects = append(sh.defects, platform.Defect{Path: u.At, Breaks: u.Breaks})
	}
	slices.SortFunc(sh.defects, func(a, b platform.Defect) int { return strings.Compare(a.Path, b.Path) })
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
			"where the two are of separate units, tag each with its own (tyto capture tag --in " + roost.SanitizedDir +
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
			"primary, which roost compare holds the tree to in place of the machine; check the machine was made of it"}
	}
	f.Value = entries
	if why := p.startsOn(c.tree, id, e, f); why != "" {
		f.Value, f.Replace = nil, false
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
		bundle, err = roost.Starting(fsys, holder, e)
	}
	switch {
	case err != nil:
		return "the tree does not load with the capture listed: roost check says why once it is"
	case bundle == "":
		return "no bundle of the tree is at the levels the capture shows, with the set's captures: add one, or list it " +
			"by hand"
	}
	if why := serve.Models(p.o.roost, admission.Request{Platform: tree, Bundle: bundle,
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
	keyed := p.o.table.Rules[s.Family()].Key.Image.Pattern != ""
	var out []capSet
	for _, c := range p.o.sets.lists {
		topology := p.doc("platforms/" + c.tree + "/topology.yaml")
		if text(nodeAt(topology, "/controllers/"+escaped(c.controller)+"/family")) != s.Family() {
			continue
		}
		k := c.set.Key
		if keyed && (k == nil || !imaged || k.Image != (platform.Image{Line: img.Line, Channel: img.Channel,
			Version: img.Version})) || !keyed && k != nil {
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

// reads is what a propose run has read of the roost's captures, so that it verifies none twice: the captures verified,
// by verifiedKey, and what it read of each.
type reads struct {
	verified map[string]bool
	others   map[string]other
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
	read   bool
	family string
	model  [2]string
	texts  map[string]string
}

// other is the capture name as the run reads it, with its relays' texts where texts asks for them: opened once a run for
// each, as its report verifies once a run.
func (p *proposer) other(name string, texts bool) other {
	if o, ok := p.reads.others[name]; ok && (!o.read || !texts || o.texts != nil) {
		return o
	}
	var x other
	// Each capture verifies with its own waivers, so the ones the run was given for its capture are not passed on.
	req := Request{Roost: p.o.req.Roost, Capture: name, Denylist: p.o.req.Denylist}
	if o, err := open(req, false, p.reads.verified); err == nil {
		x = other{read: true, family: o.store.Family(), model: modelsOf(o.store)}
		if texts {
			x.texts = relayTexts(o.store, o.table.Rules[o.store.Family()])
		}
		o.close()
	}
	p.reads.others[name] = x
	return x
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

func (p *proposer) pageSize(g Gap) {
	owner, typ := relayOf(g.Pointer), path.Base(g.Pointer)
	var sizes []int
	for _, r := range p.o.store.Resources() {
		if ownerOf(r) != owner || pagedType(r) != typ {
			continue
		}
		m, _ := object(r.Body)
		l, _ := memberOf(m, "Members").(List)
		sizes = append(sizes, len(l))
	}
	f := p.familyAt(g, g.Pointer)
	n, notes := pageOf(sizes)
	if n > 0 {
		f.Value = valued(n)
	}
	f.Judgements = notes
	p.put(f)
}

// pageOf is the page size the members of the pages shown give, 0 for none, and a judgement where they leave it open. A
// page with a next is full but where the controller cut it short, so the largest is the likeliest size.
func pageOf(sizes []int) (int, []string) {
	most := slices.Max(append([]int{0}, sizes...))
	switch {
	case most == 0:
		return 0, []string{"no page shows its members: say how many a page holds"}
	case slices.ContainsFunc(sizes, func(n int) bool { return n != most }):
		return most, []string{"the collections of the type show pages of several sizes: the largest is proposed"}
	}
	return most, nil
}

// formedHeads is the headers hs as an answer the family states writes them: each a form, its value as captured where it
// is a form tyto knows the shape of and stated, the value the family states of it where it states it, else blank; and
// a judgement naming the headers left blank or cut.
func formedHeads(hs []wire.Header, length int, stated [][]string) (List, []string) {
	var out List
	var blank []string
	for _, h := range hs {
		if !headerToken.MatchString(h.Name) {
			blank = append(blank, "?")
			continue
		}
		i := slices.IndexFunc(stated, func(s []string) bool { return len(s) == 2 && strings.EqualFold(s[0], h.Name) })
		v, ok := formedValue(h.Name, h.Value, length)
		if i >= 0 {
			v, ok = stated[i][1], true
		}
		if !ok {
			blank = append(blank, h.Name)
		}
		out = append(out, List{h.Name, v})
	}
	if len(blank) == 0 {
		return out, nil
	}
	return out, []string{"no form tyto knows the shape of, so blank or cut: " + strings.Join(blank, ", ")}
}

// formedValue is a header's value as proposed, and whether it is the value whole: a length is the proposed body's; a
// content type and the others tyto knows the shape of are kept where they have it; an authentication challenge keeps
// its scheme alone; any other value, a date's among them, is blank.
func formedValue(name, v string, length int) (string, bool) {
	switch n := strings.ToLower(name); {
	case n == "content-length":
		return strconv.Itoa(length), true
	case n == "www-authenticate":
		s := authScheme.FindString(v)
		return s, s == v && s != ""
	case headerForms[n] != nil && headerForms[n].MatchString(v):
		return v, true
	}
	return "", false
}

// formedBody is a body as proposed, and judgements: a JSON object of at most 4 KiB with each text that is no form left
// blank, or none.
func formedBody(b []byte) (string, []string) {
	switch m, ok := object(b); {
	case len(b) == 0:
		return "", nil
	case len(b) > maxAnswerBody:
		return "", []string{"the body is over 4 KiB: write it by hand"}
	case !ok:
		return "", []string{"the body is no JSON object: write it by hand"}
	case longName(m):
		return "", []string{"a member's name is over 64 characters: write the body by hand"}
	default:
		return string(jsonOf(formed(m))), nil
	}
}

// longName says whether v names a member, at any depth, by more than a name a form has.
func longName(v any) bool {
	switch v := v.(type) {
	case Map:
		return slices.ContainsFunc(v, func(m Member) bool { return len(m.Key) > maxRegistry || longName(m.Val) })
	case List:
		return slices.ContainsFunc(v, longName)
	}
	return false
}

// formed is v with each value that is no form blank: a registry's message id or code, a type and a severity are forms;
// a number is a value, made 0, and null and a truth are forms.
func formed(v any) any {
	switch v := v.(type) {
	case Map:
		out := make(Map, len(v))
		for i, m := range v {
			out[i] = Member{m.Key, formed(m.Val)}
		}
		return out
	case List:
		out := make(List, len(v))
		for i, e := range v {
			out[i] = formed(e)
		}
		return out
	case string:
		if len(v) <= maxRegistry && (registryID.MatchString(v) || odataType.MatchString(v) || severities[v]) {
			return v
		}
		return ""
	case Raw:
		if v != "null" {
			return Raw("0")
		}
	}
	return v
}

// jsonOf is v, as object reads it, written as compact JSON in the order read.
func jsonOf(v any) []byte {
	var b bytes.Buffer
	var write func(v any)
	str := func(s string) {
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(s)
		b.Truncate(b.Len() - 1)
	}
	write = func(v any) {
		switch v := v.(type) {
		case Map:
			b.WriteByte('{')
			for i, m := range v {
				if i > 0 {
					b.WriteByte(',')
				}
				str(m.Key)
				b.WriteByte(':')
				write(m.Val)
			}
			b.WriteByte('}')
		case List:
			b.WriteByte('[')
			for i, e := range v {
				if i > 0 {
					b.WriteByte(',')
				}
				write(e)
			}
			b.WriteByte(']')
		case string:
			str(v)
		case Raw:
			b.WriteString(string(v))
		case bool:
			b.WriteString(strconv.FormatBool(v))
		}
	}
	write(v)
	return b.Bytes()
}

// nodeAt is the node at a JSON Pointer under n, a document or not, nil where there is none.
func nodeAt(n *yaml.Node, pointer string) *yaml.Node {
	if n != nil && n.Kind == yaml.DocumentNode {
		if len(n.Content) == 0 {
			return nil
		}
		n = n.Content[0]
	}
	if pointer == "" || n == nil {
		return n
	}
	for _, seg := range strings.Split(pointer, "/")[1:] {
		seg = strings.NewReplacer("~1", "/", "~0", "~").Replace(seg)
		switch n.Kind {
		case yaml.MappingNode:
			var next *yaml.Node
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == seg {
					next = n.Content[i+1]
				}
			}
			n = next
		case yaml.SequenceNode:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(n.Content) {
				return nil
			}
			n = n.Content[i]
		default:
			return nil
		}
		if n == nil {
			return nil
		}
	}
	return n
}

// text is a scalar node's value, "" for none.
func text(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

// escaped is s as one segment of a JSON Pointer.
func escaped(s string) string { return strings.NewReplacer("~", "~0", "/", "~1").Replace(s) }

// Text is the proposals as YAML documents, each a fragment preceded by comments that say what it closes, where it goes,
// what is left to judge and what it waits on.
func (p Proposals) Text() string {
	var b strings.Builder
	for _, f := range p.Fragments {
		fmt.Fprintf(&b, "---\n# proposed: %s %s %d\n# file: %s\n", p.Capture, f.Class, f.Count, cmp.Or(f.File, "-"))
		switch {
		case f.Create:
			b.WriteString("# create\n")
		case f.Replace:
			fmt.Fprintf(&b, "# replaces: %s\n", f.At)
		default:
			fmt.Fprintf(&b, "# at: %s\n", cmp.Or(f.At, "-"))
		}
		for _, j := range f.Judgements {
			fmt.Fprintf(&b, "# judgement: %s\n", j)
		}
		for _, n := range f.Needs {
			fmt.Fprintf(&b, "# needs capability: %s\n", n)
		}
		if f.Then != "" {
			fmt.Fprintf(&b, "# then: %s\n", f.Then)
		}
		if f.Value != nil {
			b.WriteString(strings.TrimPrefix(string(Emit(f.Value)), " "))
		}
	}
	if p.More > 0 {
		fmt.Fprintf(&b, "---\n# more: %s %d gaps past the bound of their class are not proposed: do what the fragments "+
			"of that class say, then propose again\n", p.Capture, p.More)
	}
	return b.String()
}
