// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sineferro/roost/format/machinefile"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/ingest/importer"
)

// etag proposes the form of the controller's hex tags over the captures of the family the value stands for: the form most
// of their images show where it stands at the defaults, and each image that shows another stated apart, each judged by the
// tags of every capture that shows it. A capture tells forms apart only by what it shows evidence of.
func (p *proposer) etag(g Gap) {
	owner := relayOf(g.Pointer)
	f := p.familyAt(g, g.Pointer)
	var shown []tagForm
	var all []shapes
	none := 0
	for _, s := range p.speaking(g.Pointer, f.At) {
		switch t := s.tags[owner]; {
		case t == nil:
		case len(t.digits) == 0:
			none++
		default:
			shown, all = append(shown, t.shows()), append(all, s)
		}
	}
	var notes []string
	if none > 0 {
		notes = []string{fmt.Sprintf("%d captures of the family show no tag of hex digits: they are left out", none)}
	}
	var keys []string
	var of []shapes
	by, forms := map[string]*tagTally{}, map[string]tagForm{}
	for i, t := range completed(shown) {
		if t == nil {
			continue
		}
		k := fmt.Sprintf("%+v", *t)
		if by[k] == nil {
			by[k], forms[k] = newTally(), *t
		}
		by[k].join(all[i].tags[owner])
		keys, of = append(keys, k), append(of, all[i])
	}
	if n := len(all) - len(of); n > 0 {
		notes = append(notes, fmt.Sprintf("%d captures show too little of their tags to say which of the forms the others "+
			"show is theirs: they are left out", n))
	}
	if len(keys) == 0 {
		why := "no tag is hex digits: say how the controller tags its bodies"
		if len(all) > 0 {
			why = "no capture shows one form of the tags: write it by hand"
		}
		p.judge(f, slices.Concat([]string{why}, notes, p.unread())...)
		return
	}
	b := p.ballot(keys, of, nil, "the tags", owner != string(answerer.BMC))
	notes = slices.Concat(notes, p.unread(), b.notes)
	if b.why != "" {
		p.judge(f, append([]string{b.why}, notes...)...)
		return
	}
	deflt, from, judged, needs := by[b.deflt].form(forms[b.deflt])
	f.Value, f.Judgements, f.Needs = statedFrom(deflt, from), slices.Concat(judged, notes), needs
	fs := []Fragment{f}
	same := 0
	for _, x := range b.apart {
		v, from, judged, needs := by[x.key].form(forms[x.key])
		if bytes.Equal(Emit(v), Emit(deflt)) {
			same++
			continue
		}
		apart := p.imageAt(g, x.image, []Member{{strings.TrimPrefix(g.Pointer, "/defaults/"), statedFrom(v, from)}}, judged)
		apart[0].Needs = needs
		fs = append(fs, apart...)
	}
	if same > 0 {
		fs[0].Judgements = append(fs[0].Judgements, fmt.Sprintf("%d images show tags the family's model does not tell from "+
			"the default's, of the body alone or of the path and body: they take the default", same))
		if !slices.Contains(fs[0].Needs, withPath) {
			fs[0].Needs = append(slices.Clone(fs[0].Needs), withPath)
		}
	}
	p.putAll(fs...)
}

// withPath is the capability a tag of the path and body waits on.
const withPath = "etag-with-path"

// tagTally counts the hex tags of a controller's answers by what tells their form: of each count of digits, the tags, those
// with a body to test them by, and those that are a digest of the body, or of the path and body; and the bodies that
// repeat their tag, and those of them that repeat it as the head gives it.
type tagTally struct {
	digits, bodies, paths, tested map[int]int
	lower, upper, weak, unquoted  bool
	repeats, asHead               int
}

// tagForm is the form the tags of a controller show: their most common count of digits, and of what else tells forms apart,
// each "" where they show no evidence of it, so that a capture that shows little of its tags is no form of its own.
type tagForm struct {
	digits                  int
	digest, letters, inBody string
}

const (
	ofBody, ofPath, noDigest = "body", "path", "none"
	upperCase, lowerCase     = "upper", "lower"
	asInHead, notAsInHead    = "header", "other" // how a body repeats its tag, if it does
	// sureDigits are digits enough that two tags of so many are no digests by chance.
	sureDigits = 8
)

// shows is the form the tags show. They are a digest where most of those tested are one, or where more than one of enough
// digits is, however few, as a body the sanitizer rewrote is not the one its tag was made of; they are none only where no
// tag tested is one. One alone under half is no evidence either way.
func (t *tagTally) shows() tagForm {
	n := 0
	for d, c := range t.digits {
		if c > t.digits[n] || c == t.digits[n] && d < n {
			n = d
		}
	}
	f := tagForm{digits: n}
	tested, most := t.tested[n], max(t.bodies[n], t.paths[n])
	switch {
	case most*2 > tested || most > 1 && n >= sureDigits:
		f.digest = ofBody
		if t.paths[n] > t.bodies[n] {
			f.digest = ofPath
		}
	case tested > 0 && most == 0:
		f.digest = noDigest
	}
	switch {
	case t.lower:
		f.letters = lowerCase
	case t.upper:
		f.letters = upperCase
	}
	switch {
	case t.repeats > 0 && t.asHead == t.repeats:
		f.inBody = asInHead
	case t.repeats > 0 || tested > 0:
		f.inBody = notAsInHead
	}
	return f
}

// parts are what tells forms of one count of digits apart.
func (f *tagForm) parts() []*string { return []*string{&f.digest, &f.letters, &f.inBody} }

// agrees says whether f and g are of one count of digits, and alike in all that both show.
func (f tagForm) agrees(g tagForm) bool {
	if f.digits != g.digits {
		return false
	}
	theirs := g.parts()
	for i, v := range f.parts() {
		if *v != "" && *theirs[i] != "" && *v != *theirs[i] {
			return false
		}
	}
	return true
}

// completed are the forms captures show, each with what it shows no evidence of as the others of its count of digits that
// agree with it show it, or where none of those does, as all the others do; nil for one that several forms agree with
// that differ in it.
func completed(shown []tagForm) []*tagForm {
	out := make([]*tagForm, len(shown))
	for i, f := range shown {
		full, several := f, false
		for j, part := range full.parts() {
			if *part != "" {
				continue
			}
			agreeing, all := map[string]bool{}, map[string]bool{}
			for _, g := range shown {
				v := *g.parts()[j]
				if v == "" || g.digits != f.digits {
					continue
				}
				all[v] = true
				if f.agrees(g) {
					agreeing[v] = true
				}
			}
			if len(agreeing) == 0 && len(all) == 1 {
				agreeing = all
			}
			several = several || len(agreeing) > 1
			for v := range agreeing {
				*part = v
			}
		}
		if !several {
			out[i] = &full
		}
	}
	return out
}

func newTally() *tagTally {
	return &tagTally{digits: map[int]int{}, bodies: map[int]int{}, paths: map[int]int{}, tested: map[int]int{}}
}

// add counts the answer r, tagged tag, where the tag is hex.
func (t *tagTally) add(r importer.Resource, tag string) {
	m := hexTag.FindStringSubmatch(tag)
	if m == nil {
		return
	}
	n := len(m[2])
	t.digits[n]++
	t.lower = t.lower || strings.ContainsAny(m[2], "abcdef")
	t.upper = t.upper || strings.ContainsAny(m[2], "ABCDEF")
	t.weak = t.weak || m[1] != ""
	t.unquoted = t.unquoted || !strings.Contains(tag, `"`)
	if r.Defect != "" || len(r.Body) == 0 {
		return
	}
	if in, ok := textAt(r.Body, "/@odata.etag"); ok {
		t.repeats++
		if in == tag {
			t.asHead++
		}
	}
	want := `"` + strings.ToLower(m[2]) + `"`
	t.tested[n]++
	byBody := (profile.ETag{Digits: n}).Tag(nil, r.Path, "", nil, r.Body)
	if byBody == want || `"`+(&machinefile.ETag{Digits: n}).Digest(r.Path, r.Body)+`"` == want {
		t.bodies[n]++
	}
	if `"`+(&machinefile.ETag{Digits: n, WithPath: true}).Digest(r.Path, r.Body)+`"` == want {
		t.paths[n]++
	}
}

// join counts what u does.
func (t *tagTally) join(u *tagTally) {
	for _, x := range []struct{ to, from map[int]int }{{t.digits, u.digits}, {t.bodies, u.bodies}, {t.paths, u.paths},
		{t.tested, u.tested}} {
		for n, c := range x.from {
			x.to[n] += c
		}
	}
	t.lower, t.upper = t.lower || u.lower, t.upper || u.upper
	t.weak, t.unquoted = t.weak || u.weak, t.unquoted || u.unquoted
	t.repeats, t.asHead = t.repeats+u.repeats, t.asHead+u.asHead
}

// form is the form f of the tags as a family states it and where it is from, with the judgements and capabilities it leaves,
// counted over them; what f shows no evidence of is as they show it together. Where they show none of a digest, that they are
// drawn from the controller's seed is a reading that is the characteriser's to own.
func (t *tagTally) form(f tagForm) (_ Map, from profile.From, judged, needs []string) {
	from = profile.Capture
	n := f.digits
	if len(t.digits) > 1 {
		judged = append(judged, fmt.Sprintf("the tags have %d counts of digits: the most common is proposed", len(t.digits)))
	}
	v := Map{{"digits", n}}
	if f.letters == upperCase {
		v = append(v, Member{"upper", true})
	}
	tested, bodies, paths := t.tested[n], t.bodies[n], t.paths[n]
	switch digest := cmp.Or(f.digest, t.shows().digest); {
	case digest == ofPath:
		judged = append(judged, missed(tested-paths, tested, n, "their path and body")...)
		needs = append(needs, withPath)
	case digest == ofBody && tested == 0:
		judged = append(judged, fmt.Sprintf("no tag of %d digits has a body to test it by: they are taken as a digest, as "+
			"the tags of the family's other captures are", n))
	case digest == ofBody:
		judged = append(judged, missed(tested-bodies, tested, n, "their body")...)
	case digest == noDigest && tested == 0:
		v = append(v, Member{"seeded", true})
		judged = append(judged, fmt.Sprintf("no tag of %d digits has a body to test it by: they are taken as drawn from "+
			"the controller's seed, as the tags of the family's other captures are", n))
	case tested == 0:
		from = profile.Manual
		v = append(v, Member{"seeded", true})
		judged = append(judged, fmt.Sprintf("no tag of %d digits has a body to test it by: they are taken as drawn from "+
			"the controller's seed, which is yours to own", n))
	default:
		v = append(v, Member{"seeded", true})
		judged = append(judged, fmt.Sprintf("of %d tags of %d digits, %d are a digest of their body and %d of their path "+
			"and body: they are drawn from the controller's seed", tested, n, bodies, paths))
	}
	switch {
	case t.repeats > 0 && t.asHead == t.repeats:
		v = append(v, Member{"inBody", "header"})
	case t.repeats > 0:
		judged = append(judged, fmt.Sprintf("%d of %d bodies repeat their tag in another form than the head's: say how "+
			"the controller writes it", t.repeats-t.asHead, t.repeats))
	}
	if t.weak {
		needs = append(needs, "etag-weak")
	}
	if t.unquoted {
		needs = append(needs, "etag-unquoted")
	}
	return v, from, judged, needs
}

// missed is the judgement on the k of t tags of n digits that are no digest of what the rest are, none where all are.
func missed(k, t, n int, of string) []string {
	if k == 0 {
		return nil
	}
	said := fmt.Sprintf("%d of %d tags of %d digits are no digest of %s, as the rest are: a body the sanitizer rewrote is "+
		"one", k, t, n, of)
	if k*2 >= t {
		said += ", but they are no fewer than the rest: check that the controller tags no bodies another way"
	}
	return []string{said}
}
