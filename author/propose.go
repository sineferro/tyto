// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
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
	// place is the place of the value whose from alone At is, "" where At is the value's own: the two are one place to
	// the run, so that no run proposes both.
	place string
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
// gauge's reading, a page size, the version of the image its key cuts, a relay's level, collection type names, header
// names and the unauthorised answer's member names, as the docs list them; every other text is a form or blank, so that
// what the sanitizer missed has few ways through.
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
		// Its relays' texts are read from the store open, which reading them for another capture would open again. Opened
		// with the run's waivers, it is not read as the others are, each with its own, which what is read over its family
		// reads it as.
		if _, ok := rs.others[o.name]; !ok || r.Waivers == "" {
			rs.others[o.name] = other{read: true, waived: r.Waivers != "", family: o.store.Family(),
				model: modelsOf(o.store), texts: relayTexts(o.store, o.table.Rules[o.store.Family()]), shapes: shapesOf(o.store)}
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
	maxHead        = 64 // the headers of an error head, or of the unauthorised answer
	maxIDs         = 64 // the message ids kept of one error body
	maxRegistry    = 64
	versionPattern = `(?P<version>` + levelWord + `)`
)

var (
	// A registry's version is dotted, or written as a schema's is: v1_4_0.
	registryID  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*((\.[0-9]+){2,3}|\.v[0-9]+_[0-9]+_[0-9]+)\.[A-Za-z][A-Za-z0-9]*$`)
	registryPre = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*((\.[0-9]+){2,3}|\.v[0-9]+_[0-9]+_[0-9]+)\.$`)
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
	overs  map[string]int
	holed  map[string]int // the room the rows of a pattern leave each bundle, by its file, over the capture
	shapes []shapes       // the shapes of the family's captures, read once
	left   int            // the captures of the roost that could not be read for shapes, of whatever family
	out    []Fragment
	err    error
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
	if slices.ContainsFunc(fs, p.entered) {
		fs = slices.Clone(fs)
		for i := range fs {
			fs[i].Value = nil
			fs[i].Judgements = append(slices.Clip(fs[i].Judgements), "the run proposes another entry of the image: apply "+
				"that, then propose again")
		}
	}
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
					f = restated(f, n)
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

// entered says whether f adds an entry of an image to the family that the run has added one of already, with another
// value, as a family states an image once.
func (p *proposer) entered(f Fragment) bool {
	l, list := f.Value.(List)
	if !list || f.File != p.family || f.At != "/images" {
		return false
	}
	if _, same := p.run().at[f.File+"\x00"+f.At+"\x00"+string(Emit(l))]; same {
		return false
	}
	part := func(name string) string { t, _ := memberOf(l[0].(Map), name).(string); return t }
	return entryIn(p.now(p.family), importer.Image{Line: part("line"), Channel: part("channel"),
		Version: part("version")}) >= 0
}

// restated is f where its file states a value at its place already, n: one a family states with where it is from is
// proposed again where that is neither a capture nor a hand, its from alone where the captures show the value stated,
// else whole; any other is judged. The caller's class must read a value it gives with a from over every capture of the
// family: what one capture shows would overwrite a guess another bears out.
func restated(f Fragment, n *yaml.Node) Fragment {
	v, valued := f.Value.(Map)
	from := profile.From(text(nodeAt(n, "/from")))
	switch {
	case !valued || len(v) != 2 || v[0].Key != "value" || n.Kind != yaml.MappingNode ||
		nodeAt(n, "/value") == nil:
		f.Value = nil
		f.Judgements = append(f.Judgements, "the file states it already: settle it by hand")
	case says(from):
		f.Value = nil
		f.Judgements = append(f.Judgements, "the file states it from a capture or by hand, so it is not proposed again: "+
			"settle it by hand")
	case sameValue(nodeAt(n, "/value"), v[0].Val):
		f.place, f.At, f.Value, f.Replace = f.At, f.At+"/from", v[1].Val, true
		f.Judgements = append(f.Judgements, "the captures show the value the family states as "+string(from)+
			": its from alone is proposed")
	default:
		f.Replace = true
		f.Judgements = append(f.Judgements, "replaces the value the family states as "+string(from)+
			", which the captures do not show")
	}
	return f
}

// sameValue says whether the value a file states, n, is v, read as YAML reads both.
func sameValue(n *yaml.Node, v any) bool {
	var stated, shown any
	if n.Decode(&stated) != nil || yaml.Unmarshal(Emit(Map{{"v", v}}), &shown) != nil {
		return false
	}
	m, _ := shown.(map[string]any)
	return reflect.DeepEqual(stated, m["v"])
}

// once keeps f from proposing what another capture of the run proposes: entries of a list it proposes already are
// dropped, and a value at a place it proposes is judged, as the same or as another.
func (p *proposer) once(f *Fragment) {
	key := f.File + "\x00" + cmp.Or(f.place, f.At)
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
	case was == f.At+"\x00"+string(Emit(Map{{"v", f.Value}})):
		f.Value, f.Judgements = nil, append(f.Judgements, "another capture of the run proposes it: apply that, and the gap "+
			"closes")
	default:
		f.Value, f.Judgements = nil, append(f.Judgements, "another capture of the run proposes another value here: settle "+
			"which by hand, then propose again")
	}
}

// record counts f among what the run proposes, as once reads it.
func (p *proposer) record(f Fragment) {
	key := f.File + "\x00" + cmp.Or(f.place, f.At)
	if l, list := f.Value.(List); list && !f.Create && !f.Replace {
		for _, e := range l {
			p.run().at[key+"\x00"+string(Emit(List{e}))] = ""
		}
		return
	}
	p.run().at[key] = f.At + "\x00" + string(Emit(Map{{"v", f.Value}}))
}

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

// unescaped is a segment of a JSON Pointer as the key it names.
func unescaped(seg string) string { return strings.NewReplacer("~1", "/", "~0", "~").Replace(seg) }
