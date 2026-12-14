// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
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
// on a listing.
type Gaps struct {
	Capture string `json:"capture"`
	Gaps    []Gap  `json:"gaps"`
	More    int    `json:"more,omitempty"`
}

// maxGaps is the most gaps one capture lists.
var maxGaps = 4096

// maxCaptures is the most captures a roost's gaps are listed for at once.
var maxCaptures = 64

// ErrSets is a roost whose controller sets cannot be read as a tree's are: its platform trees are for roost check to say.
var ErrSets = errors.New("author: the roost's controller sets cannot be read")

// Find lists the gaps of the capture req names, or of every sanitized capture of the roost when it names none, each after its
// report verifies as a scaffold's capture does. A capture refused is the whole run's refusal, which names it.
func Find(req Request) ([]Gaps, error) {
	names := []string{req.Capture}
	if req.Capture == "" {
		var err error
		if names, err = capturesOf(req.Roost); err != nil {
			return nil, err
		}
	}
	var out []Gaps
	for _, name := range names {
		r := req
		r.Capture = name
		g, err := gapsOf(r)
		if err != nil {
			// Over every capture, the refusal alone would not say which one to fix; a capture's name is the roost's.
			return nil, fmt.Errorf("%w: capture %s", err, name)
		}
		out = append(out, g)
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

// gapsOf lists the gaps of one capture, whose family and platform trees are the roost's.
func gapsOf(req Request) (Gaps, error) {
	o, err := open(req, true)
	if err != nil {
		return Gaps{}, err
	}
	defer o.close()
	var l lister
	l.family(o)
	l.platform(o, o.sets)
	g := Gaps{Capture: o.name}
	g.Gaps, g.More = listed(l.gaps, maxGaps)
	return g, nil
}

// listed is at most most of gaps, in order, and how many it leaves out. The room is shared out among the classes a turn
// at a time, in their order, and each keeps its first gaps, so that one class of many gaps leaves out none of the rest.
func listed(gaps []Gap, most int) ([]Gap, int) {
	all := append([]Gap{}, gaps...) // never nil, so that a capture with no gaps lists them as empty, not null
	slices.SortFunc(all, compareGaps)
	if len(all) <= most {
		return all, 0
	}
	count := map[string]int{}
	var classes []string
	for _, g := range all {
		if count[g.Class] == 0 {
			classes = append(classes, g.Class)
		}
		count[g.Class]++
	}
	room := map[string]int{}
	for left := most; left > 0; {
		for _, c := range classes {
			if left > 0 && room[c] < count[c] {
				room[c]++
				left--
			}
		}
	}
	out := make([]Gap, 0, most)
	for _, g := range all {
		if room[g.Class] > 0 {
			room[g.Class]--
			out = append(out, g)
		}
	}
	return out, len(all) - most
}

func compareGaps(a, b Gap) int {
	return cmp.Or(strings.Compare(a.Class, b.Class), strings.Compare(a.File, b.File), strings.Compare(a.Pointer, b.Pointer))
}

// lister collects gaps, naming nothing but where each is.
type lister struct{ gaps []Gap }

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
	file   string
	places map[string]bool
}

// setsNaming reads the controller sets of the roost's platform trees, a tree whose sets name the capture giving the places
// its sets state.
func setsNaming(r *roost.Roost, capture string) (bound, error) {
	var b bound
	root := r.Dir()
	y := yamlread.New(yamlread.Limits{Bytes: 384 << 10, Files: 1024, Total: 64 << 20, Nodes: 4 << 20, Width: 32 << 10, Depth: 64,
		KeyWork: 2 * (32 << 10) * (32 << 10)})
	trees, err := listing(root, "platforms", 256)
	if err != nil {
		return b, err
	}
	for _, tree := range trees {
		var named []held
		var stated []string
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
					doc, err = y.Parse(data)
				}
				var set platform.ControllerSet
				if err == nil {
					err = yamlread.Decode(doc, &set)
				}
				if err != nil {
					return b, ErrSets
				}
				for i, e := range set.Captures {
					switch {
					case e.Sanitized == capture:
						named = append(named, held{at, i, e, set.Key})
					case e.Sanitized == "" && e.Machine != "":
						b.machines = append(b.machines, held{at, i, e, set.Key})
					}
				}
				for _, r := range set.Stated {
					stated = append(stated, r.At)
				}
			}
		}
		if len(named) > 0 {
			b.names = append(b.names, named...)
			t := binding{file: named[0].file, places: map[string]bool{}}
			for _, at := range stated {
				t.places[at] = true
			}
			b.trees = append(b.trees, t)
		}
	}
	return b, nil
}

// listing is the entries of dir, a directory the roost may not hold, at most most of them, those of dotfiles left out.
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
	return es, nil
}

// platform lists what the capture shows that the sets naming it do not state: the measures no row binds, and the states
// and levels their entries for it do not tag.
func (l *lister) platform(o *opened, b bound) {
	var rs []generate.Resource
	for _, r := range o.store.Resources() {
		if r.Defect == "" {
			rs = append(rs, generate.Resource{Path: r.Path, Body: r.Body, Controller: string(cmp.Or(r.Controller, answerer.BMC))})
		}
	}
	// A set made of a machine records no capture: it is taken for this one's where it is keyed by the image this one shows,
	// or where neither has a key to tell them apart, and then what it binds cannot be charged to this one.
	k, keyed := o.store.Key()
	machines := slices.DeleteFunc(slices.Clone(b.machines), func(h held) bool {
		if !keyed || h.key == nil {
			return keyed || h.key != nil
		}
		return h.key.Image != platform.Image{Line: k.Line, Channel: k.Channel, Version: k.Version}
	})
	if len(b.names) == 0 && len(machines) > 0 {
		l.add(Untagged, "", "/captures", 1)
		for _, h := range machines {
			l.add(Unlinked, h.file, fmt.Sprintf("/captures/%d", h.index), 1)
		}
		return
	}
	// Each tree that names the capture is its own platform: a measure one binds is still unbound in another.
	trees := b.trees
	if len(trees) == 0 {
		trees = []binding{{}}
	}
	for _, q := range generate.Aliases(rs, o.table.Rules[o.store.Family()].Aliases).Quantities {
		if q.Kind != generate.Gauge && q.Kind != generate.Counter && q.Kind != generate.Discrete {
			continue
		}
		for _, t := range trees {
			if !t.places[q.ID()] {
				l.add(Quantity, t.file, q.ID(), 1)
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

// scopeOf is the errors and bodies the profile states for the controller id, and where the family says them.
func scopeOf(p profile.Profile, id string) (errs profile.Errors, bodies profile.Bodies, prefix string) {
	if id == string(answerer.BMC) {
		return p.Errors, p.Bodies, "/defaults"
	}
	r := p.Relays[id]
	return r.Errors, r.Bodies, "/defaults/relays/" + id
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
			errs, _, prefix := scopeOf(p, ownerOf(*a))
			if a.Status == http.StatusNotFound && statable(a.Form) && !says(errs.NotFound.From) {
				l.add(AnswerForm, file, prefix+"/errors/notFound", 1)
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
		if _, bodies, prefix := scopeOf(p, id); !says(bodies.ETag.From) {
			l.add(ETagForm, file, prefix+"/bodies/etag", tags[id])
		}
	}
	forms := map[string]int{}
	for _, r := range s.Failures() {
		if r.Form == importer.FormRedfish {
			forms[ownerOf(r)]++
		}
	}
	for _, id := range slices.Sorted(maps.Keys(forms)) {
		errs, _, prefix := scopeOf(p, id)
		for _, m := range []struct {
			name   string
			stated bool
		}{{"envelope", says(errs.Envelope.From)}, {"code", says(errs.Code.From)}, {"messageId", says(errs.MessageID.From)}} {
			if !m.stated {
				l.add(ErrorForm, file, prefix+"/errors/"+m.name, forms[id])
			}
		}
	}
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

// Text is the gaps as lines, one each, of its class, file, pointer and count, and a line for those left out.
func (g Gaps) Text() string {
	var b strings.Builder
	for _, x := range g.Gaps {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%d\t%s\n", g.Capture, x.Class, cmp.Or(x.File, "-"), x.Count, x.Pointer)
	}
	if g.More > 0 {
		fmt.Fprintf(&b, "%s\tmore\t-\t%d\t-\n", g.Capture, g.More)
	}
	return b.String()
}
