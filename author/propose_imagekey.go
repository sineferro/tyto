// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
)

// imageKey proposes the key rule over the first member every capture of the family names the BMC's image by that a
// pattern is fitted to, with the model and board a key needs where the family names none, and the key of each set that
// lists a capture of the family, at the version the rule cuts from it, since once the family has a key, a set with none
// fails.
func (p *proposer) imageKey(g Gap) {
	rules := p.o.table.Rules[p.o.store.Family()]
	f := p.familyAt(g, "/key/image")
	captures := p.familyShapes()
	members, evidence := imageSources(captures, rules.Roles)
	judge := func(why ...string) {
		f.Value, f.Judgements = nil, slices.Concat(why, p.unread())
		p.put(f)
	}
	var m imageMember
	var rule profile.ImageSource
	judged := ""
	for _, x := range members {
		src := profile.Source{Role: "image", Pointer: x.pointer}
		var why string
		if src.Pattern, why = fittedImage(src, x.texts); src.Pattern != "" {
			m, judged = x, why
			rule, _ = profile.ImageSource{Source: src}.Ready()
			break
		}
		judged = why
	}
	if m.path == "" {
		judge(evidence + "; " + cmp.Or(judged, "and the BMC has no one manager whose firmware version is dotted in each: "+
			"write the rule by hand"))
		return
	}
	rs := p.roles(g)
	f.Value = Map{{"role", rs.role("image", m.path)}, {"pointer", m.pointer}, {"pattern", rule.Pattern}}
	switch {
	case m.pointer == managerVersion:
		f.Judgements = []string{"the key reads the firmware version of the BMC's manager: " + evidence}
	case !m.shown:
		f.Judgements = []string{"the key reads an inventory member that nothing shows is the BMC's, check that it is: " +
			evidence}
	}
	if n := len(slices.DeleteFunc(slices.Clone(members), func(x imageMember) bool {
		return x.pointer == managerVersion
	})); n > 1 && m.pointer == memberVersion {
		f.Judgements = append(f.Judgements, fmt.Sprintf("%d inventory members could name the image: the first is proposed", n))
	}
	f.Judgements = slices.Concat(f.Judgements, []string{judged}, p.unread())
	key := []Fragment{f}
	if rules.Key.Model == (profile.Source{}) {
		for i, part := range []struct{ name, role string }{{"model", "system"}, {"board", "chassis"}} {
			at := captures[0].models[i]
			if at == "" || slices.ContainsFunc(captures, func(s shapes) bool { return s.models[i] != at }) {
				judge("the captures show no one system and chassis model for the key's model and board")
				return
			}
			m := p.familyAt(g, "/key/"+part.name)
			m.Value = Map{{"role", rs.role(part.role, at)}, {"pointer", "/Model"}}
			key = append(key, m)
		}
	}
	// What the run proposed for an earlier capture of the family says all there is to say of the sets of the others.
	_, again := p.run().at[p.family+"\x00/key/image"]
	rs.put(key)
	// A set's key waits on the family's; while the capture is staged, the set's key is the characteriser's to write.
	if len(rs.waiting) > 0 || p.staged {
		return
	}
	var files []string
	for _, h := range p.o.sets.names {
		files = append(files, h.file)
	}
	for _, l := range p.o.sets.lists {
		if !again && !slices.Contains(files, l.file) && slices.ContainsFunc(captures, l.holds) {
			files = append(files, l.file)
		}
	}
	for _, file := range files {
		p.put(p.setKey(g, file, m, rule))
	}
}

// holds says whether the set lists the capture s is of.
func (c capSet) holds(s shapes) bool {
	return slices.ContainsFunc(c.set.Captures, func(e platform.Capture) bool { return e.Sanitized == s.name })
}

// setKey is the key of the set file that lists captures of the family: the version rule cuts from the text of the member
// m, where every capture of the family the set lists gives the same.
func (p *proposer) setKey(g Gap, file string, m imageMember, rule profile.ImageSource) Fragment {
	f := Fragment{Class: g.Class, Count: g.Count, File: file, At: "/key"}
	versions := map[string]bool{}
	for _, l := range p.o.sets.lists {
		for _, s := range p.familyShapes() {
			if l.file == file && l.holds(s) {
				_, _, v, _ := rule.Cut(textOf(s.images, m.path, m.pointer))
				versions[v] = true
			}
		}
	}
	switch {
	case len(versions) == 0:
		f.Judgements = []string{"no capture the set lists is read over the family, so none gives its version: write it by hand"}
	case len(versions) > 1:
		f.Judgements = []string{fmt.Sprintf("the captures the set lists run images of %d versions, and a set is keyed by "+
			"one: list each in a set of its own", len(versions))}
	case versions[""]:
		f.Judgements = []string{"the family's key does not cut the name of the image its captures run: write its version"}
	default:
		for v := range versions {
			f.Value = Map{{"image", Map{{"version", v}}}}
		}
	}
	return f
}

// imageText is a text a capture's BMC gives that may name its image: the version of an inventory member that could, or
// the firmware version of a manager of its own; related says of an inventory member that it is related to a manager.
type imageText struct {
	path, pointer, text string
	related             bool
}

// imageMember is a member every capture of a family names its image by, with the text each gives, in their order, and
// whether each shows that it names the BMC's.
type imageMember struct {
	path, pointer string
	texts         []string
	shown         bool
}

// The pointers an image's name is read at, of an inventory member and of a manager.
const (
	memberVersion  = "/Version"
	managerVersion = "/FirmwareVersion"
)

// imageTextsOf are the texts of the capture s holds that may name its image, by path, the inventory's first.
func imageTextsOf(s *importer.Store) []imageText {
	var out []imageText
	add := func(at, pointer string, related bool) {
		if r, ok := s.Resource(at); ok {
			if t, ok := textAt(r.Body, pointer); ok {
				out = append(out, imageText{at, pointer, t, related})
			}
		}
	}
	members, related := imageMembers(s)
	for _, at := range members {
		add(at, memberVersion, related)
	}
	for _, r := range s.Resources() {
		if r.Defect == "" && ownerOf(r) == string(answerer.BMC) && managerPath.MatchString(r.Path) {
			add(r.Path, managerVersion, false)
		}
	}
	return out
}

// textOf is the text of texts at path and pointer, "" for none.
func textOf(texts []imageText, path, pointer string) string {
	for _, t := range texts {
		if t.path == path && t.pointer == pointer {
			return t.text
		}
	}
	return ""
}

// shownBMCs says whether the capture of texts shows that its member at path names the BMC's own image: by a relation to a
// manager, and by that or the dotted version of the one manager that gives one.
func shownBMCs(texts []imageText, path string) (related, shown bool) {
	var versions []string
	for _, t := range texts {
		run := dottedRun.FindString(t.text)
		if t.pointer == managerVersion && run != "" {
			versions = append(versions, run)
		}
		related = related || t.path == path && t.related
	}
	return related, related || len(versions) == 1 && versions[0] == dottedRun.FindString(textOf(texts, path, memberVersion))
}

// imageSources are the members the captures could each name the BMC's image by, in the order a key is tried over them: the
// inventory's that each capture shows is the BMC's, those related to a manager first; then the one manager that gives a
// dotted version; and where neither is there, any other of the inventory's. Each gives a dotted version in each capture,
// at a path every unit of a model gives it, or one of the family's roles, and by an id that does not hold the version, as
// one that does is another at the next image. It says what rules the inventory's out, by count.
func imageSources(captures []shapes, roles map[string]string) ([]imageMember, string) {
	stable := func(at string) bool { return unitPath(at) || slices.Contains(slices.Collect(maps.Values(roles)), at) }
	var paths []string
	managers := map[string]bool{}
	for _, s := range captures {
		n := 0
		for _, t := range s.images {
			switch {
			case t.pointer == memberVersion:
				paths = append(paths, t.path)
			case dottedRun.MatchString(t.text):
				managers[t.path] = true
				n++
			}
		}
		if n == 0 {
			managers[""] = true
		}
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	var out, alike, others []imageMember
	inID, undotted, absent, units := 0, 0, 0, 0
	for _, at := range paths {
		m := imageMember{path: at, pointer: memberVersion, shown: true}
		held, plain, related := false, false, true
		for _, s := range captures {
			if t := textOf(s.images, at, memberVersion); t != "" {
				run := dottedRun.FindString(t)
				held, plain = held || run != "" && idHolds(at, run), plain || run == ""
				m.texts = append(m.texts, t)
			}
			r, shown := shownBMCs(s.images, at)
			related, m.shown = related && r, m.shown && shown
		}
		switch {
		case held:
			inID++
		case plain:
			undotted++
		case len(m.texts) < len(captures):
			absent++
		case !stable(at):
			units++
		case m.shown && related:
			out = append(out, m)
		case m.shown:
			alike = append(alike, m)
		default:
			others = append(others, m)
		}
	}
	// A version two parts share tells neither of them as the BMC's.
	if len(out) == 0 && len(alike) > 1 {
		for _, m := range alike {
			m.shown = false
			others = append(others, m)
		}
		alike = nil
		slices.SortFunc(others, func(a, b imageMember) int { return strings.Compare(a.path, b.path) })
	}
	out = append(out, alike...)
	for at := range managers {
		if len(managers) == 1 && stable(at) {
			m := imageMember{path: at, pointer: managerVersion}
			for _, s := range captures {
				m.texts = append(m.texts, textOf(s.images, at, managerVersion))
			}
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		out = others
	}
	return out, fmt.Sprintf("of %d inventory members that could name the image in %d captures, %d hold its version in "+
		"their id, %d give no dotted version, %d are not in every capture, %d have an id that may be a unit's own and %d "+
		"neither relate to a manager nor alone give its version in each", len(paths), len(captures), inID, undotted, absent,
		units, len(others))
}

// idHolds says whether the last segment of a path holds the version run, as whole numbers parted by any mark, so that the
// id 11.25 does not hold 1.2.
func idHolds(at, run string) bool {
	numbers := strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return '.'
		}
		return r
	}, path.Base(at))
	return strings.Contains("."+numbers+".", "."+run+".")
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
