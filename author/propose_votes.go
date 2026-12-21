// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/importer"
)

// familyAnswer is what is proposed of an answer over the captures of the family: the default, nil where
// none can be, the images that show another, and the judgements.
type familyAnswer struct {
	deflt  *answerShape
	images []imageAnswer
	notes  []string
}

type imageAnswer struct {
	image  importer.Image
	answer answerShape
}

// asked is an answer read over the family: where the defaults state it, the place it is proposed at, what a judgement
// calls it, whether a relayed controller gives it, and how one capture shows it, nil for not.
type asked struct {
	at, place, what string
	relayed         bool
	of              func(shapes) *answerShape
}

// unauthorised is the unauthorised answer, proposed at place.
func unauthorised(place string) asked {
	return asked{at: unauthorisedAt, place: place, what: "the answer", of: func(s shapes) *answerShape { return s.unauth }}
}

// answerOver is the answer q over the captures of the family whose value stands at its place, told apart by key and voted
// on by ballot. An answer whose body is broken is left out, and judged. Of the captures of a form, a header whose value
// is read of them, as own says, and that they differ in is blank.
func (p *proposer) answerOver(q asked, key func(*answerShape) string, own func(string) bool) familyAnswer {
	var as []answerShape
	var imgs []shapes
	broken := map[string]int{}
	for _, s := range p.speaking(q.at, q.place) {
		switch a := q.of(s); {
		case a == nil:
		case a.broken != "":
			broken[a.broken]++
		default:
			as, imgs = append(as, *a), append(imgs, s)
		}
	}
	as, fa := resolved(as)
	if len(broken) > 0 {
		n := 0
		for _, c := range broken {
			n += c
		}
		fa.notes = append([]string{fmt.Sprintf("%d captures of the family answer with a broken body (%s), which has no "+
			"form: they are left out", n, strings.Join(slices.Sorted(maps.Keys(broken)), ", "))}, fa.notes...)
	}
	fa.notes = append(fa.notes, p.unread()...)
	if len(as) == 0 {
		fa.notes = append(fa.notes, "no capture of the family answers with a form to propose: write the answer by hand")
		return fa
	}
	keys, repeats := make([]string, len(as)), map[string]bool{}
	for i := range as {
		keys[i] = key(&as[i])
		repeats[keys[i]] = as[i].repeats()
	}
	b := p.ballot(keys, imgs, repeats, q.what, q.relayed)
	if b.why != "" {
		fa.notes = slices.Concat([]string{b.why}, fa.notes, b.notes)
		return fa
	}
	fa.notes = append(fa.notes, b.notes...)
	deflt := agreed(as, key, b.deflt, own)
	fa.deflt = &deflt
	for _, x := range b.apart {
		fa.images = append(fa.images, imageAnswer{x.image, agreed(as, key, x.key, own)})
	}
	return fa
}

// ballot is what captures that each show a form settle for the family: the form that is its default, or why none is; the
// images that show another, by name; and the judgements.
type ballot struct {
	deflt string
	why   string
	apart []imageForm
	notes []string
}

type imageForm struct {
	image importer.Image
	key   string
}

// ballot settles the form of what over the captures of, each showing that of keys: the one form they show; else, where
// the family's key reads their images, the form most images show, a tie going to the one form that repeats says no of,
// and each image that shows another apart. An image whose captures differ is left out, and judged. A relayed controller's
// forms are never told apart by image, as the BMC's image, which a family states a profile by, is not its own.
func (p *proposer) ballot(keys []string, of []shapes, repeats map[string]bool, what string, relayed bool) ballot {
	forms := map[string]bool{}
	for _, k := range keys {
		forms[k] = true
	}
	imaged := p.o.table.Rules[p.o.store.Family()].Key.Image.Pattern != "" &&
		!slices.ContainsFunc(of, func(s shapes) bool { return !s.imaged })
	switch {
	case len(forms) == 1:
		return ballot{deflt: keys[0]}
	case relayed:
		return ballot{why: fmt.Sprintf("the captures show %d forms of %s, and a family states a relayed controller's by "+
			"the BMC's image, which need not be what they differ by: state it by hand", len(forms), what)}
	case !imaged:
		return ballot{why: fmt.Sprintf("the captures show %d forms of %s, which may differ by image, and the family's key "+
			"reads no image: propose the image key first", len(forms), what)}
	}
	byImage := map[importer.Image]string{}
	mixed := map[importer.Image]bool{}
	for i, k := range keys {
		img := of[i].image
		if was, ok := byImage[img]; ok && was != k {
			mixed[img] = true
		}
		byImage[img] = k
	}
	votes := map[string]int{}
	var b ballot
	for img, k := range byImage {
		if !mixed[img] {
			votes[k]++
			b.apart = append(b.apart, imageForm{img, k})
		}
	}
	if len(mixed) > 0 {
		b.notes = []string{fmt.Sprintf("the captures of %d images show more than one form each: they are proposed nothing, "+
			"and take the default", len(mixed))}
	}
	b.deflt, b.why = defaultOf(votes, repeats, what)
	b.apart = slices.DeleteFunc(b.apart, func(x imageForm) bool { return x.key == b.deflt })
	slices.SortFunc(b.apart, func(x, y imageForm) int {
		return cmp.Or(strings.Compare(x.image.Line, y.image.Line), strings.Compare(x.image.Channel, y.image.Channel),
			strings.Compare(x.image.Version, y.image.Version))
	})
	return b
}

// agreed is the form k of the answers as, the first of them with each header whose value is read of them, as own says,
// and that they differ in blank, judged by counts, and whole only where it is whole in each: one key may tell forms apart
// by less than their values.
func agreed(as []answerShape, key func(*answerShape) string, k string, own func(string) bool) answerShape {
	var of []answerShape
	for i := range as {
		if key(&as[i]) == k {
			of = append(of, as[i])
		}
	}
	out := of[0]
	out.heads, out.others = slices.Clone(out.heads), 0
	for _, a := range of {
		out.others += a.others
		if !slices.Equal(a.own, of[0].own) {
			out.own = nil
		}
	}
	for j, h := range out.heads {
		if h.name == "" || !own(h.name) {
			continue
		}
		values := map[string]bool{}
		for _, a := range of {
			values[a.heads[j].value] = true
			out.heads[j].whole = out.heads[j].whole && a.heads[j].whole
		}
		if len(values) > 1 {
			out.heads[j] = headShape{name: h.name, redacted: -1}
			out.differ = append(out.differ, fmt.Sprintf("%s differs over the %d captures that show the form, in %d "+
				"values, so none of them is proposed", h.name, len(of), len(values)))
		}
	}
	return out
}

// fromCaptures says of a header whether a proposal takes its value from the captures: not a length, which is the
// proposed body's, nor a header the family states in stated, where the family's value stands.
func fromCaptures(stated [][]string) func(string) bool {
	return func(name string) bool {
		return !strings.EqualFold(name, "Content-Length") && headerAt(stated, name, 0) < 0
	}
}

// defaultOf is the form most images show, of the images each form is shown by: where several are shown by as many, the
// one of them that sends no header twice, as a header sent twice is the odd form; else none, and why.
func defaultOf(votes map[string]int, repeats map[string]bool, what string) (string, string) {
	most := 0
	for _, n := range votes {
		most = max(most, n)
	}
	var tied, once []string
	for k, n := range votes {
		if n == most {
			tied = append(tied, k)
			if !repeats[k] {
				once = append(once, k)
			}
		}
	}
	switch {
	case len(tied) == 1:
		return tied[0], ""
	case len(once) == 1:
		return once[0], ""
	case len(tied) == 0:
		return "", "no image shows one form of " + what + ": write it by hand"
	}
	return "", fmt.Sprintf("%d forms of %s are each shown by %d images: say which is the default, and state the "+
		"others in their images", len(tied), what, most)
}

// answerShape is an answer as a family states it, read of one capture: its status, its headers each formed, and its
// body formed with the judgements on it. Broken is the fault of a body strict JSON refuses, which has no form.
type answerShape struct {
	status   int
	broken   string
	heads    []headShape
	body     string
	unformed bool // whether the body is one formedBody gives no form, which is no empty body
	notes    []string
	differ   []string    // the judgements on the headers the captures of the form differ in, left blank
	own      []headShape // of a not-found answer, its head where that is its controller's own, which a family states none of
	others   int         // of a not-found answer, the controller's not-found answers of another form
}

// headShape is a header as a family states it: its name, "" for one that is no header's, and its value formed, whole
// where it is the value as captured; redacted is the length of the value a redaction stands for, -1 for none.
type headShape struct {
	name, value string
	whole       bool
	redacted    int
}

// answerShapeOf is the answer a as a family states it.
func answerShapeOf(a importer.Resource) *answerShape {
	sh := &answerShape{status: a.Status, broken: string(a.Defect)}
	if a.Defect == "" {
		sh.body, sh.notes = formedBody(a.Body)
		sh.unformed = len(a.Body) > 0 && sh.body == ""
		sh.heads = headsOf(generate.General(generate.Headers(a.Headers)), len(sh.body))
		if len(sh.heads) > maxHead {
			sh.heads = sh.heads[:maxHead]
			sh.notes = append(sh.notes, fmt.Sprintf("the answer has over %d headers: the first are proposed", maxHead))
		}
	}
	return sh
}

// key tells forms of an answer apart: status, headers in order and body.
func (a *answerShape) key() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d\x00%t\x00%s", a.status, a.unformed, a.body)
	for _, h := range a.heads {
		fmt.Fprintf(&b, "\x00%s\x01%s", h.name, h.value)
	}
	return b.String()
}

// order tells forms of an answer apart by the names of their headers in order alone.
func (a *answerShape) order() string {
	var b strings.Builder
	for _, h := range a.heads {
		fmt.Fprintf(&b, "%s\x00", strings.ToLower(h.name))
	}
	return b.String()
}

// repeats says whether the answer sends a header twice.
func (a *answerShape) repeats() bool {
	seen := map[string]bool{}
	for _, h := range a.heads {
		if n := strings.ToLower(h.name); n != "" {
			if seen[n] {
				return true
			}
			seen[n] = true
		}
	}
	return false
}

// answer is the answer as a family states it, with the judgements on it, each header the family states in stated
// keeping that value where it has no form, and how many so kept.
func (a *answerShape) answer(stated [][]string) (Map, []string, int) {
	heads, blank, kept := stating(a.heads, stated, false, len(a.body))
	v := Map{{"status", a.status}}
	if len(heads) > 0 {
		v = append(v, Member{"headers", heads})
	}
	if a.body != "" {
		v = append(v, Member{"body", a.body})
	}
	return v, slices.Concat(a.notes, blank, a.differ), kept
}

// names tells headers as a family states them apart as order does an answer's.
func names(hs [][]string) string {
	var b strings.Builder
	for _, h := range hs {
		if len(h) > 0 {
			fmt.Fprintf(&b, "%s\x00", strings.ToLower(h[0]))
		}
	}
	return b.String()
}

// resolved is the answers with each header the sanitizer redacted in some of them settled for all, as a familyAnswer's
// judgements say: the form the others show where they show one, whole, of the length each redaction stands for, as
// a redaction is the same value redacted; else blank.
func resolved(as []answerShape) ([]answerShape, familyAnswer) {
	type seen struct {
		name         string
		in, redacted int
		lengths      []int
		forms        map[string]bool
		partial      bool
	}
	by := map[string]*seen{}
	var order []string
	for _, a := range as {
		counted := map[string]bool{}
		for _, h := range a.heads {
			k := strings.ToLower(h.name)
			s := by[k]
			if s == nil {
				s = &seen{name: h.name, forms: map[string]bool{}}
				by[k] = s
				order = append(order, k)
			}
			if !counted[k] {
				s.in++
			}
			switch {
			case h.redacted >= 0:
				if !counted[k] {
					s.redacted++
				}
				s.lengths = append(s.lengths, h.redacted)
			case h.whole:
				s.forms[h.value] = true
			default:
				s.partial = true
			}
			counted[k] = true
		}
	}
	var fa familyAnswer
	settled := map[string]headShape{}
	for _, k := range order {
		s := by[k]
		if s.redacted == 0 || k == "" {
			continue
		}
		v := ""
		for f := range s.forms {
			v = f
		}
		if len(s.forms) == 1 && !s.partial && !slices.ContainsFunc(s.lengths, func(n int) bool { return n != len(v) }) {
			settled[k] = headShape{value: v, whole: true, redacted: -1}
			fa.notes = append(fa.notes, fmt.Sprintf("%s is redacted in %d of %d captures, at the length of the form the "+
				"others show, which is proposed", s.name, s.redacted, s.in))
			continue
		}
		settled[k] = headShape{redacted: -1}
		fa.notes = append(fa.notes, fmt.Sprintf("%s is redacted in %d of %d captures, and the others show no one form of "+
			"its length: it is left blank", s.name, s.redacted, s.in))
	}
	out := make([]answerShape, len(as))
	for i, a := range as {
		out[i] = a
		out[i].heads = slices.Clone(a.heads)
		for j, h := range out[i].heads {
			if r, ok := settled[strings.ToLower(h.name)]; ok {
				r.name = h.name
				out[i].heads[j] = r
			}
		}
	}
	return out, fa
}
