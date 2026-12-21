// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
)

// notFound proposes the not-found answer over the captures of the family the value stands for: its form, and its head
// where that is not the controller's own, as most of their images show them where it stands at the defaults, and each
// image that shows another stated apart.
func (p *proposer) notFound(g Gap) {
	owner := relayOf(g.Pointer)
	f := p.familyAt(g, g.Pointer)
	fa := p.answerOver(asked{at: g.Pointer, place: f.At, what: "the not-found answer", relayed: owner != string(answerer.BMC),
		of: func(s shapes) *answerShape { return s.missed[owner] }}, (*answerShape).key, fromCaptures(nil))
	f.Judgements = fa.notes
	d := fa.deflt
	if d == nil || d.unformed {
		if d != nil {
			f.Judgements = append(f.Judgements, "the captures show it in no form a family states: say what the controller "+
				"answers")
		}
		p.put(f)
		return
	}
	f.Value = valued(d.body)
	if d.others > 0 {
		f.Judgements = append(f.Judgements, fmt.Sprintf("%d not-found answers of the controller show another form", d.others))
		f.Needs = []string{"not-found-by-prefix"}
	}
	errs := strings.TrimSuffix(strings.TrimPrefix(g.Pointer, "/defaults/"), "/notFound")
	images, notes := p.notFoundImages(g, fa.images, d, errs)
	f.Judgements = append(f.Judgements, notes...)
	head := strings.TrimSuffix(f.At, "/notFound") + "/heads/" + d.body
	heads := d.heads
	if len(heads) == 0 && p.headGuessed(head, errs, d.body) {
		if heads = d.own; len(heads) == 0 {
			f.Judgements = append(f.Judgements, "the captures show the controller's own head, which they differ in "+
				"or give none of, and the family states another: state it by hand")
		}
	}
	if p.putAll(append([]Fragment{f}, images...)...) && len(heads) > 0 {
		v, blank, _ := stating(heads, nil, false, 0)
		h := g.fragment(f.File, head)
		h.Value, h.Judgements = valued(v), slices.Concat(blank, d.notes)
		p.put(h)
	}
}

// notFoundImages are the fragments of the images whose not-found answer differs from the default d, each by its place in the
// family's entry for it, and the judgements on the images, which go with the default's. errs is where the answers are in a
// profile.
func (p *proposer) notFoundImages(g Gap, images []imageAnswer, d *answerShape, errs string) ([]Fragment, []string) {
	var fs []Fragment
	var notes []string
	for _, ia := range images {
		a := ia.answer
		var parts []Member
		if a.unformed {
			notes = append(notes, "an image shows it in no form a family states, and takes the default")
			continue
		}
		if a.body != d.body {
			parts = append(parts, Member{errs + "/notFound", valued(a.body)})
		}
		heads := a.heads
		if len(heads) == 0 && (a.body == d.body && len(d.heads) > 0 ||
			nodeAt(p.doc(p.family), "/defaults/"+errs+"/heads/"+a.body) != nil) {
			if heads = a.own; len(heads) == 0 && !p.headStated(ia.image, errs, a.body) {
				notes = append(notes, "an image shows its controller's own head, which its captures "+
					"differ in or give none of, and takes the default's: state it by hand")
			}
		}
		var apart []string
		if len(heads) > 0 && p.headStated(ia.image, errs, a.body) {
			notes = append(notes, "an image's entry states its head from a capture or by hand, which "+
				"stands: change it by hand where its captures show another")
		} else if len(heads) > 0 {
			v, blank, _ := stating(heads, nil, false, 0)
			parts, apart = append(parts, Member{errs + "/heads/" + a.body, valued(v)}), slices.Concat(blank, a.notes)
		}
		if len(parts) > 0 {
			fs = append(fs, p.imageAt(g, ia.image, parts, apart)...)
		}
	}
	return fs, notes
}

// headStated says whether the family's entry for the image img states the head of the form body, of those at errs of a
// profile, from a capture or by hand.
func (p *proposer) headStated(img importer.Image, errs, body string) bool {
	at := fmt.Sprintf("/images/%d/profile/%s/heads/%s/from", p.imageIndex(img, true), errs, body)
	return says(profile.From(text(nodeAt(p.doc(p.family), at))))
}

// headGuessed says whether serve heads an answer of the form body otherwise than as its controller heads its own, by what
// no one settled for it: a guess the family states at the place at, or the defaults' head, over an image's answer.
func (p *proposer) headGuessed(at, errs, body string) bool {
	if n := nodeAt(p.doc(p.family), at); n != nil {
		return !says(profile.From(text(nodeAt(n, "/from"))))
	}
	return nodeAt(p.doc(p.family), "/defaults/"+errs+"/heads/"+body) != nil
}

// refusedHead are the headers a family's error head may not hold: those the node frames, and those that name one resource.
var refusedHead = map[string]bool{"transfer-encoding": true, "etag": true, "allow": true, "link": true}

// missedShapeOf is the not-found answer a, its form as its body, of a controller that heads its own answers own: its head
// is none where it names the headers own does, in order and typed for the form, as the controller serves that head where
// the family states none. A head's length is filled in as it is served, so none is kept.
func missedShapeOf(a importer.Resource, own []wire.Header) *answerShape {
	sh := &answerShape{status: a.Status, broken: string(a.Defect), unformed: !statable(a.Form)}
	if sh.broken != "" || sh.unformed {
		return sh
	}
	var form profile.Form
	for _, f := range []profile.Form{profile.Page, profile.Empty, profile.Redfish} {
		if generate.FormClass(f) == a.Form {
			form = f
		}
	}
	sh.body = form.String()
	kept := slices.DeleteFunc(generate.General(generate.Headers(a.Headers)),
		func(h wire.Header) bool { return refusedHead[strings.ToLower(h.Name)] })
	same := sameHead(kept, typedHead(own, form))
	if len(kept) > maxHead {
		kept = kept[:maxHead]
		sh.notes = []string{fmt.Sprintf("the head has over %d headers: the first are proposed", maxHead)}
	}
	if sh.heads = headsOf(kept, 0); same {
		sh.heads, sh.own, sh.notes = nil, sh.heads, nil
	}
	return sh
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

// unauthorisedAt is where a family states the unauthorised answer.
const unauthorisedAt = "/defaults/sessions/unauthorized"

// unauthorized proposes the unauthorised answer over the captures of the family the value stands for: the form most of
// their images show where it stands at the defaults, and each image that shows another stated apart, whole.
func (p *proposer) unauthorized(g Gap) {
	f := p.familyAt(g, g.Pointer)
	fa := p.answerOver(unauthorised(f.At), (*answerShape).key, fromCaptures(nil))
	if fa.deflt == nil {
		p.judge(f, fa.notes...)
		return
	}
	// A stated value the captures' is proposed over keeps what it states of a header they show no form of, as no capture
	// can show a redacted one; it is replaced whole, still from the capture, and the judgement names each header kept.
	var stated [][]string
	if n := nodeAt(p.doc(f.File), f.At); n != nil && !says(profile.From(text(nodeAt(n, "/from")))) {
		stated = p.profile.Sessions.Unauthorized.V.Headers
	}
	v, notes, kept := fa.deflt.answer(stated)
	f.Value, f.Judgements, f.Replace = valued(v), slices.Concat(notes, fa.notes), kept > 0
	fs := []Fragment{f}
	for _, ia := range fa.images {
		v, notes, _ := ia.answer.answer(nil)
		fs = append(fs, p.imageAt(g, ia.image, []Member{{"sessions/unauthorized", valued(v)}}, notes)...)
	}
	p.putAll(fs...)
}

// headerOrder proposes the order of the headers of the unauthorised answer the family states, over the captures of the
// family the value stands for, each header keeping the value the family states for it: where it stands at the defaults,
// the order most of their images show, and the answer stated whole in its order for each image that shows another.
func (p *proposer) headerOrder(g Gap) {
	place := p.statedAt(unauthorisedAt)
	f := p.familyAt(g, place+"/value/headers")
	f.Replace = true
	stated := p.profile.Sessions.Unauthorized.V
	fa := p.answerOver(unauthorised(place), (*answerShape).order, fromCaptures(stated.Headers))
	if fa.deflt == nil {
		p.judge(f, fa.notes...)
		return
	}
	var fs []Fragment
	if names(stated.Headers) != fa.deflt.order() {
		heads, blank, _ := stating(fa.deflt.heads, stated.Headers, true, len(stated.Body))
		f.Value = heads
		f.Judgements = slices.Concat([]string{"replaces the headers the family states, in the order the captures show " +
			"them"}, blank, fa.deflt.differ, fa.notes)
		fs = append(fs, f)
	}
	for _, ia := range fa.images {
		heads, blank, _ := stating(ia.answer.heads, stated.Headers, true, len(stated.Body))
		v := Map{{"status", stated.Status}, {"headers", heads}}
		if stated.Body != "" {
			v = append(v, Member{"body", stated.Body})
		}
		// The answer is the family's but for its order, so it keeps the source the family states it from.
		fs = append(fs, p.imageAt(g, ia.image, []Member{{"sessions/unauthorized",
			Map{{"value", v}, {"from", string(p.profile.Sessions.Unauthorized.From)}}}},
			slices.Concat([]string{"the answer the family states, in the order the image's captures show its headers"},
				blank, ia.answer.differ))...)
	}
	if f.Value == nil && (len(fs) == 0 || len(fa.notes) > 0) {
		f.Judgements = fa.notes
		if len(f.Judgements) == 0 {
			f.Judgements = []string{"the captures show no other order to propose: settle it by hand"}
		}
		fs = append([]Fragment{f}, fs...)
	}
	p.putAll(fs...)
}

// imageAt are the fragments of the parts of the profile of the image img, each by its place in a profile: at their places
// in the family's entry for the image, or one new entry of them all where it has none. The notes go with the last.
func (p *proposer) imageAt(g Gap, img importer.Image, parts []Member, notes []string) []Fragment {
	f := g.fragment(p.family, "")
	if i := p.imageIndex(img, true); i >= 0 {
		var fs []Fragment
		for _, part := range parts {
			f.At, f.Value = fmt.Sprintf("/images/%d/profile/%s", i, part.Key), part.Val
			fs = append(fs, f)
		}
		fs[len(fs)-1].Judgements = notes
		return fs
	}
	f.At, f.Judgements = "/images", notes
	entry := imageParts(img)
	for _, part := range entry {
		if !versionTok.MatchString(part.Val.(string)) {
			f.Judgements = append(f.Judgements, "the image's name is no token: write its entry by hand")
			return []Fragment{f}
		}
	}
	prof := Map{}
	for _, part := range parts {
		prof = nested(prof, strings.Split(part.Key, "/"), part.Val)
	}
	f.Value = List{append(entry, Member{"profile", prof})}
	return []Fragment{f}
}

// nested is m with v at the path at.
func nested(m Map, at []string, v any) Map {
	if len(at) > 1 {
		under, _ := memberOf(m, at[0]).(Map)
		v = nested(under, at[1:], v)
	}
	if i := slices.IndexFunc(m, func(x Member) bool { return x.Key == at[0] }); i >= 0 {
		m[i].Val = v
		return m
	}
	return append(m, Member{at[0], v})
}

// errorForm proposes what the error bodies of the controller agree on, over the captures of the family the value stands
// for: an envelope, or the registry prefix of their codes, or of their messages' ids of their code's registry.
func (p *proposer) errorForm(g Gap) {
	owner := relayOf(g.Pointer)
	f := p.familyAt(g, g.Pointer)
	var bodies []errBody
	for _, s := range p.speaking(g.Pointer, f.At) {
		bodies = append(bodies, s.errs[owner]...)
	}
	switch path.Base(g.Pointer) {
	case "envelope":
		f.Value, f.Judgements, f.Needs = envelopeOver(bodies)
	case "code":
		var codes []string
		for _, b := range bodies {
			if b.code != "" {
				codes = append(codes, b.code)
			}
		}
		f.Value, f.Judgements = prefixed(codes, "codes")
	case "messageId":
		ids, other := ownRegistry(bodies)
		f.Value, f.Judgements = prefixed(ids, "message ids")
		if other > 0 {
			f.Judgements = append([]string{fmt.Sprintf("%d message ids of another registry than their body's code are "+
				"left out, as the family states the prefix of one", other)}, f.Judgements...)
		}
	}
	f.Judgements = append(f.Judgements, p.unread()...)
	p.put(f)
}

// ownRegistry is the message ids of the bodies of their code's registry, and how many of another it leaves out: an
// added message, such as a service's own lead one, is not of the registry the family states the prefix of. A body with
// no code that is a registry's keeps every id.
func ownRegistry(bodies []errBody) ([]string, int) {
	var ids []string
	other := 0
	for _, b := range bodies {
		reg, _, _ := strings.Cut(b.code, ".")
		for _, id := range b.ids {
			if of, _, _ := strings.Cut(id, "."); b.code != "?" && b.code != "" && id != "?" && of != reg {
				other++
				continue
			}
			ids = append(ids, id)
		}
	}
	return ids, other
}

// envelopeOver is the envelope the bodies are in, valued, where every one in either is in the same and none carries more
// than one message, which no envelope a family writes holds; else the judgement and the capability it waits on.
func envelopeOver(bodies []errBody) (any, []string, []string) {
	votes := map[string]int{}
	several := 0
	for _, b := range bodies {
		if len(b.ids) > 1 {
			several++
		}
		if env := envelopeOf(b.code, b.ids); env != "" {
			votes[env]++
		}
	}
	switch {
	case several > 0:
		return nil, []string{fmt.Sprintf("%d of %d error bodies carry more than one message, which no envelope the "+
			"family writes holds", several, len(bodies))}, []string{"error-envelope"}
	case len(votes) == 1:
		for env := range votes {
			return valued(env), nil, nil
		}
	}
	return nil, []string{"the error bodies are of no one envelope the family writes"}, []string{"error-envelope"}
}

// envelopeOf is the envelope of an error body with the code and message ids given, "" where it could be either or
// neither: wrapped is a general error around one message of another id, direct the message's own code. A code or id of no
// registry agrees with no other, as its words are not kept.
func envelopeOf(code string, ids []string) string {
	last := func(s string) string { return s[strings.LastIndex(s, ".")+1:] }
	switch {
	case len(ids) == 0 || code == "" || code == "?" || ids[0] == "?":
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

// prefixed is the registry prefix that every one of names follows, valued, or a judgement naming the prefixes they
// follow, each a registry's form, and how many follow each.
func prefixed(names []string, what string) (any, []string) {
	counts := map[string]int{}
	for _, n := range names {
		pre := n[:strings.LastIndex(n, ".")+1]
		if len(pre) > maxRegistry || !registryPre.MatchString(pre) {
			pre = ""
		}
		counts[pre]++
	}
	if len(counts) == 1 && counts[""] == 0 {
		for pre := range counts {
			return valued(pre), nil
		}
	}
	var shown []string
	for _, pre := range slices.Sorted(maps.Keys(counts)) {
		if pre != "" {
			shown = append(shown, fmt.Sprintf("%s in %d", pre, counts[pre]))
		}
	}
	if counts[""] > 0 {
		shown = append(shown, fmt.Sprintf("no registry's in %d", counts[""]))
	}
	if len(shown) == 0 {
		shown = []string{"no error body shows one"}
	}
	return nil, []string{"the " + what + " follow no one registry prefix: " + strings.Join(shown, ", ")}
}

// valued is v as a family states a value the capture shows.
func valued(v any) Map { return statedFrom(v, profile.Capture) }

// statedFrom is v as a family states it, and where it is from.
func statedFrom(v any, from profile.From) Map { return Map{{"value", v}, {"from", string(from)}} }

// relayOf is the controller a family's pointer is of.
func relayOf(pointer string) string {
	if rest, ok := strings.CutPrefix(pointer, "/defaults/relays/"); ok {
		id, _, _ := strings.Cut(rest, "/")
		return id
	}
	return string(answerer.BMC)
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
