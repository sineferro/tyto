// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
)

// The classes of a gap, which are all there are.
const (
	AnswerForm  = "answer-form"  // an answer the capture shows that the family states no form of
	HeaderOrder = "header-order" // the order of the headers of an answer, which the family states otherwise
	ETagForm    = "etag-form"    // the ETags the capture shows, which the family states no form of
	ErrorForm   = "error-form"   // the error bodies the capture shows, which the family states no form of
	Quantity    = "quantity"     // a measure the capture shows that no stated row of the platform binds
	State       = "state"        // a named state the capture shows that the set's capture entry does not tag
	Level       = "level"        // a level of a relayed controller the capture shows that the set's entry does not tag
	Unlinked    = "unlinked"     // a set whose capture entry names a machine, not a capture, which the gaps cannot follow
	Untagged    = "untagged"     // a capture no set of the roost's platform trees names
	Fingerprint = "fingerprint"  // answers the family's fingerprint names no controller of
	ImageKey    = "image-key"    // an inventory member naming the BMC image, which the family's key does not read
	Unkeyed     = "unkeyed"      // the BMC's image, or the level of a relay that answered, that the family's key cannot read
	PageSize    = "page-size"    // a collection the capture shows in pages, whose type the family states no page size of
	Defect      = "defect"       // answers at a path that strict JSON refuses, which the sets naming the capture do not declare
	Refused     = "refused"      // a capture of the roost the aids cannot read, listed alone in a run over every capture
)

// Gap is one thing the capture shows that the roost does not say. File is where the roost would say it, and Pointer the place
// in that file, or for a measure the place in the capture; Count is how many answers or states show it. It is never a value
// the capture holds: a name only, and a path only as the roost's own files and the capture's resources are named.
type Gap struct {
	Class   string `json:"class"`
	File    string `json:"file,omitempty"`
	Pointer string `json:"pointer"`
	Count   int    `json:"count"`
}

// Gaps is what one capture shows that the roost does not say, in a fixed order. More counts the gaps left out past the bound
// on a class. Known counts the answers no mark names a controller of at the Redfish service's own documents, which are no
// gap: no family could name theirs. Refused, where the capture cannot be read, says why in the words of its refusal, which
// quote nothing of it.
type Gaps struct {
	Capture string `json:"capture"`
	Gaps    []Gap  `json:"gaps"`
	More    int    `json:"more,omitempty"`
	Known   int    `json:"known,omitempty"`
	Refused string `json:"refused,omitempty"`
}

// maxGaps is the most gaps one capture lists of a class, so that the many of one, such as the measures of a capture no
// tree binds yet, leave room for the rest.
var maxGaps = 4096

// maxCaptures is the most captures a roost's gaps are listed for at once.
var maxCaptures = 64

// ErrSets is a roost whose controller sets cannot be read as a tree's are: its platform trees are for roost check to say.
var ErrSets = errors.New("author: the roost's controller sets cannot be read")

// Find lists the gaps of the capture req names, or of every sanitized capture of the roost when it names none, each after its
// report verifies as a scaffold's capture does. A capture named that is refused is the run's refusal. Over every capture,
// one refused for what is its own, as its report or family, is listed as refused, and the rest are read; a refusal of the
// roost's, or of a capture that carries the marker, is the whole run's, which names the capture.
func Find(req Request) ([]Gaps, error) {
	return each(req, func(r Request) (Gaps, error) {
		o, err := open(r, true, nil)
		if err != nil {
			return Gaps{}, err
		}
		defer o.close()
		return listed(o), nil
	}, func(name, why string) Gaps { return Gaps{Capture: name, Gaps: []Gap{}, Refused: why} })
}

// own says whether err refuses a capture for what is its own, which a run over every capture lists and goes on past:
// its report, its family, or what the importer makes of it. A value its verify finds is a leak, which no gap stands for.
func own(err error) bool {
	return !errors.Is(err, ErrFinding) && slices.ContainsFunc([]error{ErrCapture, ErrReport, ErrFamily, importer.ErrMalformed,
		importer.ErrLimit, importer.ErrVersion, importer.ErrDefect}, func(e error) bool { return errors.Is(err, e) })
}

// each is what of makes of the capture req names, or of each sanitized capture of the roost in name order where it names
// none, where refused makes what stands for one refused for what is its own, by its name and the words of its refusal.
func each[T any](req Request, of func(Request) (T, error), refused func(name, why string) T) ([]T, error) {
	names := []string{req.Capture}
	if req.Capture == "" {
		var err error
		if names, err = capturesOf(req.Roost); err != nil {
			return nil, err
		}
	}
	var out []T
	for _, name := range names {
		r := req
		r.Capture = name
		x, err := of(r)
		if err != nil && req.Capture == "" && own(err) {
			x, err = refused(name, strings.TrimPrefix(err.Error(), "author: ")), nil
		}
		if err != nil {
			// Over every capture, the refusal alone would not say which one to fix; a capture's name is the roost's.
			return nil, fmt.Errorf("%w: capture %s", err, name)
		}
		out = append(out, x)
	}
	return out, nil
}

// maxEntries is the most entries of any directory the aids read, counting what is no capture or set as well.
var maxEntries = 4096

// entries is every entry of d, which is refused past the bound, so that none is left out unseen. A read that fails is
// fs.ErrInvalid, for the caller to put in its own words.
func entries(d *os.File) ([]fs.DirEntry, error) {
	var out []fs.DirEntry
	for {
		es, err := d.ReadDir(256)
		if out = append(out, es...); len(out) > maxEntries {
			return nil, ErrBounds
		}
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fs.ErrInvalid
		}
	}
}

// capturesOf is the sanitized captures a roost holds, by name, which are its directories there.
func capturesOf(dir string) ([]string, error) {
	r, err := roost.Open(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	d, err := r.Dir().Open(roost.SanitizedDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrCapture
	}
	defer d.Close()
	es, err := entries(d)
	if errors.Is(err, ErrBounds) {
		return nil, err
	}
	if err != nil {
		return nil, ErrCapture
	}
	var names []string
	for _, e := range es {
		if e.IsDir() && roost.ValidID(e.Name()) {
			names = append(names, e.Name())
		}
	}
	if len(names) > maxCaptures {
		return nil, ErrBounds
	}
	slices.Sort(names)
	return names, nil
}

// listed is the gaps of one capture, whose family and platform trees are the roost's, in order and to the bound.
func listed(o *opened) Gaps {
	var l lister
	l.family(o)
	l.platform(o, o.sets)
	l.defects(o.rep.Undeclared, o.sets)
	g := Gaps{Capture: o.name, Known: l.known}
	g.Gaps, g.More = rationed(l.gaps, maxGaps)
	return g
}

// rationed is gaps in order, at most most of each class, each class keeping its first, and how many it leaves out: so
// that one class of many gaps leaves out none of the rest.
func rationed(gaps []Gap, most int) ([]Gap, int) {
	all := slices.SortedFunc(slices.Values(gaps), compareGaps)
	out, more := []Gap{}, 0 // never nil, so that a capture with no gaps lists them as empty, not null
	for i, g := range all {
		if i >= most && all[i-most].Class == g.Class {
			more++
			continue
		}
		out = append(out, g)
	}
	return out, more
}

func compareGaps(a, b Gap) int {
	return cmp.Or(strings.Compare(a.Class, b.Class), strings.Compare(a.File, b.File), strings.Compare(a.Pointer, b.Pointer))
}

// lister collects gaps, naming nothing but where each is.
type lister struct {
	gaps  []Gap
	known int // as Gaps counts them
}

func (l *lister) add(class, file, pointer string, n int) {
	if n > 0 {
		l.gaps = append(l.gaps, Gap{class, file, shown(pointer), n})
	}
}

// shown is a name from the capture as it may be printed: its first 512 bytes, those outside the characters of a path, a
// pointer and a place replaced by a question mark, so that nothing a capture holds can shape a line of output.
func shown(s string) string {
	s = s[:min(len(s), 512)]
	return strings.Map(func(r rune) rune {
		if r < 0x80 && nameChar.MatchString(string(r)) {
			return r
		}
		return '?'
	}, s)
}

var nameChar = regexp.MustCompile(`[A-Za-z0-9/_.#@:$~%+=,-]`)

// statable says whether a family can state a not-found answer of this class, which only the three forms it names are.
func statable(c importer.BodyClass) bool {
	return c == importer.FormHTML || c == importer.FormEmpty || c == importer.FormRedfish
}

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
	tree := strings.Join(strings.SplitN(named.file, "/", 3)[:2], "/") + "/"
	level := cmp.Or(named.entry.Levels[owner], shown[owner])
	if !roost.ValidID(level) {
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
		var named []held
		var stated []platform.StatedRow
		bySet := map[string][]platform.StatedRow{}
		controllers, err := listing(root, "platforms/"+tree.Name()+"/controllers", 64)
		if err != nil {
			return b, err
		}
		for _, c := range controllers {
			levels, err := listing(root, "platforms/"+tree.Name()+"/controllers/"+c.Name(), 64)
			if err != nil {
				return b, err
			}
			for _, l := range levels {
				at := "platforms/" + tree.Name() + "/controllers/" + c.Name() + "/" + l.Name()
				data, err := y.File(root.FS(), at)
				var doc *yaml.Node
				if err == nil {
					doc, err = platform.Parse(y, data)
				}
				var set platform.ControllerSet
				if err == nil {
					err = yamlread.Decode(doc, &set)
				}
				if err != nil {
					return b, ErrSets
				}
				if len(set.Captures) > 0 {
					b.lists = append(b.lists, capSet{at, tree.Name(), c.Name(), set})
				}
				// A machine stands for the capture it was made of only in a set that lists no capture beside it.
				lists := slices.ContainsFunc(set.Captures, func(e platform.Capture) bool { return e.Sanitized != "" })
				for i, e := range set.Captures {
					switch {
					case e.Sanitized == capture:
						named = append(named, held{at, i, e, set.Key})
					case e.Machine != "" && !lists:
						b.machines = append(b.machines, held{at, i, e, set.Key})
					}
				}
				stated = append(stated, set.Stated...)
				bySet[at] = set.Stated
			}
		}
		if len(named) > 0 {
			b.names = append(b.names, named...)
			rows, found, err := startRows(root, y, tree.Name(), named[0], bySet)
			if err != nil {
				return b, err
			}
			if !found {
				rows = stated
			}
			b.trees = append(b.trees, binding{named: named[0], rows: rows})
		}
	}
	return b, nil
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
	data, err := y.File(root.FS(), "platforms/"+tree+"/bundles/"+name+".yaml")
	var doc *yaml.Node
	if err == nil {
		doc, err = platform.Parse(y, data)
	}
	var bundle platform.Bundle
	if err == nil {
		err = yamlread.Decode(doc, &bundle)
	}
	if err != nil {
		return nil, false, ErrSets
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
		if !roost.ValidID(strings.TrimSuffix(e.Name(), ".yaml")) {
			return nil, ErrSets
		}
	}
	slices.SortFunc(es, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return es, nil
}

// platform lists what the capture shows that the sets naming it do not state: the measures no row binds, and the states
// and levels their entries for it do not tag.
func (l *lister) platform(o *opened, b bound) {
	rs := o.resources()
	machines := o.unlinked()
	if len(b.names) == 0 && len(machines) > 0 {
		l.add(Untagged, "", "/captures", 1)
		for _, h := range machines {
			l.add(Unlinked, h.file, fmt.Sprintf("/captures/%d", h.index), 1)
		}
		return
	}
	// Each tree that names the capture is its own platform: a measure one binds is still unbound in another.
	owners := map[string]string{}
	for _, r := range rs {
		owners[r.Path] = r.Controller
	}
	shown := relayLevels(o.store, rs)
	places := make([]map[string]bool, len(b.trees))
	for _, q := range generate.Aliases(rs, o.table.Rules[o.store.Family()].Aliases).Quantities {
		if q.Kind != generate.Gauge && q.Kind != generate.Counter && q.Kind != generate.Discrete {
			continue
		}
		if len(b.trees) == 0 {
			l.add(Quantity, "", q.ID(), 1)
		}
		path, _, _ := strings.Cut(q.ID(), "#")
		for i, t := range b.trees {
			// A row of any set the start selects binds the place, as a tree scaffolded before a relay's measures went in
			// the relay's own set binds them in the BMC's: a second row of it would be one the tree refuses.
			if places[i] == nil {
				places[i] = t.places(rs)
			}
			if !places[i][q.ID()] {
				l.add(Quantity, measureSet(t.named, owners[path], shown), q.ID(), 1)
			}
		}
	}
	if len(b.names) == 0 {
		l.add(Untagged, "", "/captures", 1)
		return
	}
	for _, h := range b.names {
		missing := 0
		for _, st := range o.rep.States {
			if !slices.Contains(h.entry.States, st) {
				missing++
			}
		}
		l.add(State, h.file, fmt.Sprintf("/captures/%d/states", h.index), missing)
		for _, id := range slices.Sorted(maps.Keys(relayLevels(o.store, rs))) {
			if h.entry.Levels[id] == "" {
				l.add(Level, h.file, fmt.Sprintf("/captures/%d/levels/%s", h.index, id), 1)
			}
		}
	}
}

// unlinked are the entries of the sets that name a machine and no capture that are taken for the capture's: a set made of
// a machine records no capture, so it is taken for this one's where it is keyed by the image this one shows, or where
// neither has a key to tell them apart, and then what it binds cannot be charged to this one.
func (o *opened) unlinked() []held {
	k, keyed := o.store.Key()
	return slices.DeleteFunc(slices.Clone(o.sets.machines), func(h held) bool {
		if !keyed || h.key == nil {
			return keyed || h.key != nil
		}
		return h.key.Image != platform.Image{Line: k.Line, Channel: k.Channel, Version: k.Version}
	})
}

// defects lists the declarations the capture's broken bodies need, in each set that names it, or under no file where
// none does.
func (l *lister) defects(us []importer.Undeclared, b bound) {
	for _, u := range us {
		if len(b.names) == 0 {
			l.add(Defect, "", u.At, u.Answers)
		}
		for _, h := range b.names {
			l.add(Defect, h.file, u.At, u.Answers)
		}
	}
}

// relayLevels are the relayed controllers the capture answers for, by id, each with the level it shows.
func relayLevels(s *importer.Store, rs []generate.Resource) map[string]string {
	out := map[string]string{}
	for _, r := range rs {
		if r.Controller != string(answerer.BMC) && roost.ValidID(r.Controller) {
			if img, ok := s.RelayImage(r.Controller); ok && img.Version != "" {
				out[r.Controller] = img.Version
			}
		}
	}
	return out
}

// scope is what the profile states of how one controller answers, and where the family says it.
type scope struct {
	errs    profile.Errors
	bodies  profile.Bodies
	queries profile.Queries
	prefix  string
}

// scopeOf is the scope of the controller id in the profile.
func scopeOf(p profile.Profile, id string) scope {
	if id == string(answerer.BMC) {
		return scope{p.Errors, p.Bodies, p.Queries, "/defaults"}
	}
	r := p.Relays[id]
	return scope{r.Errors, r.Bodies, r.Queries, "/defaults/relays/" + id}
}

func ownerOf(r importer.Resource) string { return string(cmp.Or(r.Controller, answerer.BMC)) }

// probes lists the forms of the answers to the probes the family states none of: a not-found answer's, and the unauthorised
// answer's, whose headers are in an order the family states otherwise.
func (l *lister) probes(ps []importer.Probe, p profile.Profile, file string) {
	for _, pr := range ps {
		a := pr.Answer
		if a == nil {
			continue
		}
		switch pr.ID {
		case capdir.ProbeUnknownPath:
			sc := scopeOf(p, ownerOf(*a))
			if a.Status == http.StatusNotFound && statable(a.Form) && !says(sc.errs.NotFound.From) {
				l.add(AnswerForm, file, sc.prefix+"/errors/notFound", 1)
			}
		case capdir.ProbeNoCredentials:
			if a.Status != http.StatusUnauthorized {
				continue
			}
			switch u := p.Sessions.Unauthorized; {
			case !says(u.From):
				l.add(AnswerForm, file, "/defaults/sessions/unauthorized", 1)
			case !sameOrder(u.V.Headers, generate.General(generate.Headers(a.Headers))):
				l.add(HeaderOrder, file, "/defaults/sessions/unauthorized/headers", 1)
			}
		}
	}
}

// family lists what the capture shows of how its controllers answer that the family it was taken of states no form of.
func (l *lister) family(o *opened) {
	s := o.store
	img, _ := s.Image()
	p, _ := o.table.Select(profile.Key{Family: s.Family(), Line: img.Line, Channel: img.Channel, Version: img.Version})
	file := "families/" + s.Family() + ".yaml"
	l.probes(s.Probes(), p, file)
	tags := map[string]int{}
	for _, r := range s.Resources() {
		if slices.ContainsFunc(r.Headers, func(h importer.Header) bool { return strings.EqualFold(h.Name, "ETag") }) {
			tags[ownerOf(r)]++
		}
	}
	for _, id := range slices.Sorted(maps.Keys(tags)) {
		if sc := scopeOf(p, id); !says(sc.bodies.ETag.From) {
			l.add(ETagForm, file, sc.prefix+"/bodies/etag", tags[id])
		}
	}
	forms := map[string]int{}
	for _, r := range s.Failures() {
		if r.Form == importer.FormRedfish {
			forms[ownerOf(r)]++
		}
	}
	for _, id := range slices.Sorted(maps.Keys(forms)) {
		sc := scopeOf(p, id)
		for _, m := range []struct {
			name   string
			stated bool
		}{{"envelope", says(sc.errs.Envelope.From)}, {"code", says(sc.errs.Code.From)},
			{"messageId", says(sc.errs.MessageID.From)}} {
			if !m.stated {
				l.add(ErrorForm, file, sc.prefix+"/errors/"+m.name, forms[id])
			}
		}
	}
	open, known := o.unnamed()
	l.add(Fingerprint, file, "/fingerprint/controllers", len(open))
	l.known = known
	for _, m := range o.unread() {
		l.add(Unkeyed, file, m.at, 1)
	}
	if o.table.Rules[s.Family()].Key.Image.Pattern == "" {
		members, _ := imageMembers(s)
		l.add(ImageKey, file, "/key/image", len(members))
	}
	pages := map[string]int{}
	for _, r := range s.Resources() {
		if typ := pagedType(r); typ != "" {
			if sc := scopeOf(p, ownerOf(r)); !says(sc.queries.PerPage[typ].From) {
				pages[sc.prefix+"/queries/perPage/"+typ]++
			}
		}
	}
	for _, at := range slices.Sorted(maps.Keys(pages)) {
		l.add(PageSize, file, at, pages[at])
	}
}

var (
	inventoryPath = regexp.MustCompile(`^/redfish/v1/UpdateService/FirmwareInventory/[^/]+$`)
	managerPath   = regexp.MustCompile(`^/redfish/v1/Managers/[^/]+$`)
	typeName      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,127}$`)
)

// imageMembers are the BMC's firmware inventory members that could name its image, by path: those related to a manager
// where any is, as it says, else every one that gives a version.
func imageMembers(s *importer.Store) ([]string, bool) {
	var all, related []string
	for _, r := range s.Resources() {
		if r.Defect != "" || ownerOf(r) != string(answerer.BMC) || !inventoryPath.MatchString(r.Path) {
			continue
		}
		if _, ok := textAt(r.Body, "/Version"); !ok {
			continue
		}
		all = append(all, r.Path)
		if m, ok := object(r.Body); ok && slices.ContainsFunc(links(m, "RelatedItem"), managerPath.MatchString) {
			related = append(related, r.Path)
		}
	}
	if len(related) > 0 {
		return related, true
	}
	return all, false
}

// links are the @odata.id of each entry of the array member name of m.
func links(m Map, name string) []string {
	var out []string
	l, _ := memberOf(m, name).(List)
	for _, e := range l {
		if e, ok := e.(Map); ok {
			if id, ok := memberOf(e, "@odata.id").(string); ok {
				out = append(out, id)
			}
		}
	}
	return out
}

// memberOf is the value of the member name of m, nil where it has none.
func memberOf(m Map, name string) any {
	for _, x := range m {
		if x.Key == name {
			return x.Val
		}
	}
	return nil
}

// pagedType is the type of a collection the capture shows the first page of, a page with a link to the next, or "" for
// any other answer.
func pagedType(r importer.Resource) string {
	if r.Defect != "" || !bytes.Contains(r.Body, []byte("Members@odata.nextLink")) {
		return ""
	}
	m, ok := object(r.Body)
	if _, next := memberOf(m, "Members@odata.nextLink").(string); !ok || !next {
		return ""
	}
	if _, list := memberOf(m, "Members").(List); !list {
		return ""
	}
	if t, _ := memberOf(m, "@odata.type").(string); !odataType.MatchString(t) {
		return ""
	}
	if typ := redfish.TypeOf(r.Body); typeName.MatchString(typ) {
		return typ
	}
	return ""
}

// says says whether a value was stated by whoever wrote the family: a baseline's stand-in is not.
func says(f profile.From) bool { return f == profile.Capture || f == profile.Manual }

// sameOrder says whether the family's headers of an answer and the capture's name the same headers in the same order.
func sameOrder(stated [][]string, captured []wire.Header) bool {
	if len(stated) != len(captured) {
		return false
	}
	for i, h := range stated {
		if len(h) == 0 || !strings.EqualFold(h[0], captured[i].Name) {
			return false
		}
	}
	return true
}

// Text is the gaps as lines, one each, of its class, file, pointer and count, and a line each for those left out
// and for the known answers.
func (g Gaps) Text() string {
	var b strings.Builder
	for _, x := range g.Gaps {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%d\t%s\n", g.Capture, x.Class, cmp.Or(x.File, "-"), x.Count, x.Pointer)
	}
	if g.More > 0 {
		fmt.Fprintf(&b, "%s\tmore\t-\t%d\t-\n", g.Capture, g.More)
	}
	if g.Known > 0 {
		fmt.Fprintf(&b, "%s\tknown\t-\t%d\t/fingerprint/controllers\n", g.Capture, g.Known)
	}
	if g.Refused != "" {
		fmt.Fprintf(&b, "%s\t%s\t-\t1\t%s\n", g.Capture, Refused, g.Refused)
	}
	return b.String()
}
