// SPDX-License-Identifier: BSD-3-Clause

package admission

import (
	"cmp"
	"errors"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sineferro/roost/errobj"
	"github.com/sineferro/roost/format/machinefile"
	"github.com/sineferro/roost/format/naming"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/redfish"
	"github.com/sineferro/tyto/ingest/importer"
)

// Capture is what a start serves in place of a platform tree's own capture: exactly one form.
type Capture struct {
	Machine   string   // a roost machine, expanded with these switches turned on
	On        []string // only with Machine
	Dir       string   // a capture directory the operator names
	Sanitized string   // a sanitized capture of the roost, by name
}

// Request is what a start is asked to be.
type Request struct {
	Platform, Bundle string // Platform "" replays the capture; Bundle "" is the tree's only bundle
	Capture          *Capture
	Family           string // the capture's family where it is not the one the capture records
	Pin              bool   // a write is stored as a pin, which a modelled node cannot
	// Machine reads a machine of the roost by name, for a caller that holds machines read already; nil reads its file.
	Machine func(name string) (*machinefile.Machine, error)
	// Tree is the files of Platform, for a caller that holds a tree the roost does not, as one it would write, loaded at
	// Bundle; nil loads the roost's.
	Tree fs.FS
	// Room is the bytes that may still be read of sanitized captures, which the capture read lessens: requests that share it
	// are held to it together, one after another. Nil bounds each capture alone.
	Room *int64
}

// Relay is a controller the node serves behind the exposing one: when it answers, and the profile it answers by.
type Relay struct {
	ID        string
	Readiness platform.Readiness
	Profile   profile.Relay
	Answered  bool // whether the capture holds a resource it answered; a relay that did not is dark and served by no controller
}

// Selected is the BMC's profile for the family the capture was imported as and the image its bodies give.
type Selected struct {
	Family  string
	Profile profile.Profile
	// Key and Why name the key no profile was found for and the reason, when the family's defaults are served in place
	// of one; both are empty for a profile of the key.
	Key, Why string
}

// Resolved is a start resolved: its capture imported, its platform loaded, its profile selected and its relays listed.
// Only Resolve makes one. It holds what every node of a start shares and nothing a node keeps of itself.
type Resolved struct {
	store  *importer.Store
	report importer.Report
	pl     *platform.Platform
	table  profile.Table
	sel    Selected
	relays []Relay
	pin    bool
	bundle string
	users  profile.IPMIUsers // whose IPMI's users are, as the platform's bundles that serve it say

	// The roost's sanitized capture the start serves, "" and nil for none, and its digest, taken when first asked for.
	sanitized string
	digest    func() (string, error)
}

// Resolve is what a start is asked to be, resolved against the roost r: nil for tyto's own families and no platform.
func Resolve(r *roostdir.Roost, req Request) (*Resolved, error) {
	if req.Platform != "" && req.Pin {
		return nil, refuse(KindPin, "", nil)
	}
	table, err := families(r)
	if err != nil {
		return nil, refuse(KindRoost, "families", err)
	}
	var (
		pl     *platform.Platform
		bundle string
	)
	switch {
	case req.Platform != "" && req.Tree != nil:
		bundle = req.Bundle
		if pl, err = platform.Load(req.Tree, platform.Selection{Bundle: bundle}); err != nil {
			return nil, refuse(KindPlatform, treePath(req.Platform), err)
		}
	case req.Platform != "":
		if pl, bundle, err = platformOf(r, req); err != nil {
			return nil, err
		}
	}
	var exposing string
	var set *platform.Set
	var users profile.IPMIUsers
	if pl != nil {
		exposing, set = pl.Exposing()
		if users, err = ipmiUsers(table, pl, treePath(req.Platform)); err != nil {
			return nil, err
		}
	}
	// A start that names no capture, or one the tree's exposing set lists, serves that one, and a refusal of it or of the
	// capture against it is the tree's; a tree with no such set is one the model refuses.
	named, kind, listed := req.Capture, KindCapture, -1
	var decl declared
	if set != nil {
		if listed = entryOf(named, set.Captures); listed >= 0 {
			ref := set.Captures[listed]
			named, kind = &Capture{Machine: ref.Machine, On: slices.Clone(ref.On), Sanitized: ref.Sanitized}, KindReference
			decl = declared{defects: ref.Defects, at: treePath(req.Platform) + "/controllers/" + set.CaptureSet + ".yaml"}
		}
	}
	if decl.stated(pl) {
		return nil, refuse(KindReference, decl.at, nil)
	}
	where, own := "", ""
	if named != nil && named.Machine != "" {
		where, own = machinePath(named.Machine), machinePath(named.Machine)
	}
	if kind == KindReference {
		where = treePath(req.Platform)
	}
	store, report, err := capture(r, table, named, req, kind, where, decl)
	if err != nil {
		return nil, err
	}
	res, err := assemble(table, store, report, pl, treePath(req.Platform), req.Pin)
	if err == nil && pl != nil {
		err = res.admit(r, req.Platform, exposing, set, listed)
		if err != nil {
			res = nil
		}
	}
	if err != nil {
		var ref *Refusal
		if errors.As(err, &ref) && ref.Where == "" {
			ref.Where = own
			if slices.Contains([]Kind{KindKey, KindTemplates}, ref.Kind) {
				ref.Where = where
			}
			if ref.Kind == KindTags {
				ref.Where = decl.at
			}
		}
		return nil, err
	}
	res.bundle, res.users = bundle, users
	if named != nil && named.Sanitized != "" {
		res.sanitized, res.digest = named.Sanitized, sync.OnceValues(func() (string, error) {
			d, err := r.CaptureDigest(named.Sanitized)
			if err != nil {
				return "", refuse(KindCapture, decl.at, err)
			}
			return d, nil
		})
	}
	return res, nil
}

// Sanitized names the roost's sanitized capture the start serves; none for a start of a machine or of a capture
// directory.
func (r *Resolved) Sanitized() string { return r.sanitized }

// SanitizedDigest is the digest of the sanitized capture the start serves, as roostdir.CaptureDigest gives it; none where it
// serves none. It is taken once, when first asked for, so a check that never asks reads no capture twice. A capture that
// cannot be digested is refused, at the set file that names it.
func (r *Resolved) SanitizedDigest() (string, error) {
	if r.sanitized == "" {
		return "", nil
	}
	return r.digest()
}

// ErrNoBundle is a bundle the platform tree does not hold.
var ErrNoBundle = errors.New("admission: the platform tree holds no such bundle")

// To is how a running start moves to another bundle of its platform tree: req, which names no capture, resolved at that
// bundle, serving the primary capture of that bundle's exposing set, with the request's family and pin setting kept. A
// bundle the tree lacks is ErrNoBundle. Several nodes may call it at once.
func To(r *roostdir.Roost, req Request) func(bundle string) (*Resolved, error) {
	return func(bundle string) (*Resolved, error) {
		bundles, err := r.Bundles(req.Platform)
		if err != nil {
			return nil, refuse(KindPlatform, treePath(req.Platform), err)
		}
		if !slices.Contains(bundles, bundle) {
			return nil, ErrNoBundle
		}
		at := req // the nodes of a start share this function
		at.Bundle = bundle
		return Resolve(r, at)
	}
}

// LevelOf is how a node of the start req moves to another bundle of its tree: To, serving each bundle's own capture
// whatever capture of the roost it started on, since a machine's switches are those of the bundle it started at. A start
// with no tree, or of a capture directory the operator names, has none; one that levels names no family and no pin, which
// only a capture directory takes, and reads its machines as the start did.
func LevelOf(r *roostdir.Roost, req Request) func(bundle string) (*Resolved, error) {
	if req.Platform == "" || req.Capture != nil && req.Capture.Dir != "" {
		return nil
	}
	return To(r, Request{Platform: req.Platform, Machine: req.Machine})
}

// entryOf is the index of the capture c names among those a set lists: a nil c names the primary, and a capture that is
// none of them is -1. A capture is the entry whose machine it names, with the same switches on, or whose sanitized capture.
func entryOf(c *Capture, listed []platform.Capture) int {
	if c == nil {
		return 0
	}
	return slices.IndexFunc(listed, func(e platform.Capture) bool {
		return c.Dir == "" && c.Machine == e.Machine && c.Sanitized == e.Sanitized &&
			slices.Equal(slices.Sorted(slices.Values(c.On)), slices.Sorted(slices.Values(e.On)))
	})
}

// For is the request that starts one machine of a roost as the roost declares it.
func For(s roostdir.Launch) Request {
	return Request{Platform: s.Tree, Bundle: s.Bundle, Capture: &Capture{Machine: s.Machine, On: slices.Clone(s.On),
		Sanitized: s.Sanitized}}
}

func refuse(k Kind, where string, cause error) *Refusal {
	r := Refuse(k, cause)
	r.Where = where
	return r
}

func machinePath(name string) string { return "machines/" + name + ".yaml" }

// treePath is the layout path of the platform tree named, or none for none.
func treePath(name string) string {
	if name == "" {
		return ""
	}
	return "platforms/" + name
}

// families are tyto's own families and, with a roost, its, read again for each start: an edit of the roost's families
// is seen by the next start.
func families(r *roostdir.Roost) (profile.Table, error) {
	if r == nil {
		return profile.Families()
	}
	return profile.Families(r.Families())
}

// platformOf is the platform tree req names, at its one bundle where none is named, and that bundle.
func platformOf(r *roostdir.Roost, req Request) (*platform.Platform, string, error) {
	where := treePath(req.Platform)
	if r == nil {
		return nil, "", refuse(KindPlatform, where, nil)
	}
	bundle := req.Bundle
	if bundle == "" {
		bundles, err := r.Bundles(req.Platform)
		switch {
		case err != nil:
			return nil, "", refuse(KindPlatform, where, err)
		case len(bundles) > 1:
			return nil, "", refuse(KindBundle, where, nil)
		case len(bundles) == 0:
			return nil, "", refuse(KindPlatform, where, nil)
		}
		bundle = bundles[0]
	}
	pl, err := r.Platform(req.Platform, bundle)
	if err != nil {
		return nil, "", refuse(KindPlatform, where, err)
	}
	return pl, bundle, nil
}

// declared is what a set declares of one of its captures: the defects it holds on purpose, and the set file that declares
// them, where a refusal of the declaration or of a sanitized capture is.
type declared struct {
	defects []platform.Defect
	at      string
}

// stated says whether a stated row of pl binds at a path declared a defect, whose body nothing binds from: the slash forms
// of a path are one.
func (d declared) stated(pl *platform.Platform) bool {
	if len(d.defects) == 0 {
		return false
	}
	at := map[string]bool{}
	for _, f := range d.defects {
		if !strings.Contains(f.Path, "?") {
			at[strings.TrimSuffix(f.Path, "/")] = true
		}
	}
	for _, s := range pl.Sets {
		for _, r := range s.Stated {
			if path, _, _ := strings.Cut(r.At, "#"); at[strings.TrimSuffix(path, "/")] {
				return true
			}
		}
	}
	return false
}

// faults are the defects by path, as the importer takes them.
func (d declared) faults() map[string]redfish.Fault {
	if len(d.defects) == 0 {
		return nil
	}
	out := make(map[string]redfish.Fault, len(d.defects))
	for _, f := range d.defects {
		out[f.Path] = f.Breaks
	}
	return out
}

// capture is the capture c names, imported. A refusal of what c names is of kind, at where; one of the machine's capture
// itself is at the machine's file, and one of a sanitized capture or of what the reference declares of its capture is at
// the set file, decl.at. Only a reference declares defects.
func capture(r *roostdir.Roost, table profile.Table, c *Capture, req Request, kind Kind, where string, decl declared) (
	*importer.Store, importer.Report, error) {
	forms := 0
	for _, given := range []bool{c != nil && c.Machine != "", c != nil && c.Dir != "", c != nil && c.Sanitized != ""} {
		if given {
			forms++
		}
	}
	switch {
	case c == nil, forms != 1, c.Dir != "" && len(c.On) > 0, c.Sanitized != "" && len(c.On) > 0:
		return nil, importer.Report{}, refuse(KindCapture, "", nil)
	case c.Dir != "":
		s, rep, err := importer.Import(c.Dir, importer.Options{Family: req.Family, Families: table})
		if err != nil {
			return nil, importer.Report{}, refuse(KindCapture, "", err)
		}
		return s, rep, nil
	case r == nil:
		return nil, importer.Report{}, refuse(kind, where, nil)
	}
	if slices.ContainsFunc(decl.defects, func(d platform.Defect) bool { return !scenariofile.DefectPathOK(d.Path) }) {
		return nil, importer.Report{}, refuse(KindCapture, decl.at, nil)
	}
	opts := importer.Options{Family: req.Family, Families: table, Defects: decl.faults()}
	if c.Sanitized != "" {
		return sanitized(r, c.Sanitized, opts, decl.at, req.Room)
	}
	read := r.Machine
	if req.Machine != nil {
		read = req.Machine
	}
	m, err := read(c.Machine)
	if err != nil {
		return nil, importer.Report{}, refuse(kind, where, err)
	}
	if kind == KindReference && m.Platform != req.Platform {
		return nil, importer.Report{}, refuse(kind, where, nil)
	}
	x, err := m.Expand(c.On)
	if err != nil {
		return nil, importer.Report{}, refuse(kind, where, err)
	}
	opts.Family = cmp.Or(req.Family, m.Family)
	s, _, err := importer.ImportRecords(x.Records(errobj.For(x)), opts)
	if err != nil {
		at := machinePath(c.Machine)
		if errors.Is(err, importer.ErrDefect) {
			at = decl.at
		}
		return nil, importer.Report{}, refuse(KindCapture, at, err)
	}
	return s, importer.Report{}, nil
}

// sanitized is the sanitized capture name of the roost r, imported within room where it is given, which is lessened by what
// the import read, and never past the bound serve reads one capture within. A name that is no id is refused unopened.
func sanitized(r *roostdir.Roost, name string, opts importer.Options, at string, room *int64) (
	*importer.Store, importer.Report, error) {
	if !naming.Valid(name) {
		return nil, importer.Report{}, refuse(KindCapture, at, nil)
	}
	if room != nil {
		if *room <= 0 {
			return nil, importer.Report{}, refuse(KindCapture, at, importer.ErrLimit)
		}
		opts.Limits.Bytes = min(*room, importer.DefaultLimits().Bytes)
	}
	s, rep, err := importer.ImportRoot(r.Dir(), name, opts)
	switch {
	case room == nil:
	case err == nil:
		*room -= rep.Read
	case errors.Is(err, importer.ErrLimit):
		*room -= opts.Limits.Bytes
	}
	if err != nil {
		return nil, importer.Report{}, refuse(KindCapture, at, err)
	}
	return s, rep, nil
}

// assemble is the resolution of a capture imported on the families of table, modelled on pl, the tree at where, or
// replayed: its profile selected and its relays listed.
func assemble(table profile.Table, store *importer.Store, report importer.Report, pl *platform.Platform, where string,
	pin bool) (*Resolved, error) {
	if pl != nil && pin {
		return nil, refuse(KindPin, "", nil)
	}
	family := store.Family()
	if !table.Has(family) {
		return nil, refuse(KindFamily, "", nil)
	}
	res := &Resolved{store: store, report: report, pl: pl, table: table, pin: pin, sel: selected(table, store)}
	var err error
	if res.relays, err = relays(res.sel.Profile, table.Rules[family], store, pl, where); err != nil {
		return nil, err
	}
	return res, nil
}

// selected is the BMC's profile for the family the capture was imported as and the image its bodies give.
func selected(table profile.Table, s *importer.Store) Selected {
	family := s.Family()
	img, imaged := s.Image()
	p, ok := table.Select(profile.Key{Family: family, Line: img.Line, Channel: img.Channel, Version: img.Version})
	sel := Selected{Family: family, Profile: p}
	// Each part has its place, and a part the family's key does not name is a dash.
	parts := []string{family, img.Line, img.Channel, img.Version}
	for i, part := range parts {
		if part == "" {
			parts[i] = "-"
		}
	}
	sel.Key = strings.Join(parts, " ")
	switch {
	case !imaged:
		sel.Key, sel.Why = family, "the capture gives no BMC image: family defaults"
	case !ok:
		sel.Why = "no profile for this key: family defaults"
	}
	return sel
}

// relays lists the controllers p relays, which hold only if: every key p relays is a controller the family's fingerprint
// names, other than the BMC; every controller that answered a relayed resource of the capture is one p relays; and, on pl,
// every join goes to one p relays and every one p relays has a join from a controller that is exposed. A join that fails
// is refused at the tree, where. A controller p relays that pl's topology does not hold, and that the capture shows no
// trace of, is no relay of the node: the machine has none, whatever its family's profile says. One dark in the capture is
// the machine's, and a tree without it is refused.
func relays(p profile.Profile, rules profile.CaptureRules, s *importer.Store, pl *platform.Platform, where string) ([]Relay,
	error) {
	ids := slices.Sorted(maps.Keys(p.Relays))
	named := func(id string) bool {
		_, ok := rules.Fingerprint.Controllers[id]
		return ok && id != string(answerer.BMC)
	}
	if slices.ContainsFunc(ids, func(id string) bool { return !named(id) }) {
		return nil, refuse(KindRelays, "", nil)
	}
	answered := map[string]bool{}
	for r := range s.Lent() {
		if c := cmp.Or(r.Controller, answerer.BMC); c != answerer.BMC {
			if _, ok := p.Relays[string(c)]; !ok {
				return nil, refuse(KindRelays, "", nil)
			}
			answered[string(c)] = true
		}
	}
	var out []Relay
	for _, id := range ids {
		ready := platform.Always
		if pl != nil {
			if _, held := pl.Topology.Controllers[id]; !held && s.Relay(rules, id) == importer.Absent {
				continue
			}
			i := slices.IndexFunc(pl.Topology.Joins, func(j platform.Join) bool {
				return j.To == id && len(pl.Topology.Controllers[j.From].Exposed) > 0
			})
			if i < 0 {
				return nil, refuse(KindRelays, where, nil)
			}
			j := pl.Topology.Joins[i]
			if ready = j.Readiness; ready == platform.HostBootComplete && !pl.Booting(j.From) {
				return nil, refuse(KindJoin, where, nil)
			}
		}
		out = append(out, Relay{ID: id, Readiness: ready, Profile: p.Relays[id], Answered: answered[id]})
	}
	if pl != nil && slices.ContainsFunc(pl.Topology.Joins, func(j platform.Join) bool { _, ok := p.Relays[j.To]; return !ok }) {
		return nil, refuse(KindRelays, where, nil)
	}
	return out, nil
}

// Taken is when the capture was taken: the start of its run for a capture directory, else the Unix epoch.
func (r *Resolved) Taken() time.Time {
	if !r.report.Taken.IsZero() {
		return r.report.Taken
	}
	return time.Unix(0, 0).UTC()
}

// Store is the capture, imported.
func (r *Resolved) Store() *importer.Store { return r.store }

// Report is what the import found that is not the capture.
func (r *Resolved) Report() importer.Report { return r.report }

// Platform is the platform tree the capture is modelled on; nil for a replay.
func (r *Resolved) Platform() *platform.Platform { return r.pl }

// Table is the families the profile was selected from.
func (r *Resolved) Table() profile.Table { return r.table }

// Profile is the selected profile.
func (r *Resolved) Profile() Selected { return r.sel }

// Relays are the relayed controllers, sorted by id.
func (r *Resolved) Relays() []Relay { return slices.Clone(r.relays) }

// Pinned says whether a write is stored as an operator pin.
func (r *Resolved) Pinned() bool { return r.pin }

// Bundle is the bundle of the platform tree the start is at; "" for a replay.
func (r *Resolved) Bundle() string { return r.bundle }
