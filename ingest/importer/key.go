// SPDX-License-Identifier: BSD-3-Clause

package importer

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
)

// The token shapes a key's model and board are shown in, which the label is held to, and the longest each may be. The
// shapes of the image's parts are the family's pattern's, held to a token's.
var (
	modelShape = regexp.MustCompile(`^[A-Z0-9]+(?: ?-[A-Z0-9]+)*$`)
	boardShape = regexp.MustCompile(`^[A-Z0-9]+(?:-[A-Z0-9]+)*$`)
)

const maxToken = 64

// text is the one string the body at path gives at pointer, found whatever the form of the path.
func (f facts) text(path, pointer string) (string, bool) {
	fld, ok := f[path][pointer]
	if !ok {
		fld, ok = f[path+"/"][pointer]
	}
	return fld.Text, ok && fld.Count == 1 && fld.IsText
}

// rules are the rules of the family the capture is read as: the families given, else those built into tyto.
func (b *builder) rules() profile.CaptureRules {
	t := b.families
	if t.Rules == nil {
		t = embedded()
	}
	return t.Rules[b.family]
}

// sources are the members the family's key is read from.
func (b *builder) sources() []profile.Source {
	k := b.rules().Key
	out := []profile.Source{k.Image.Source, k.Model, k.Board}
	for _, id := range slices.Sorted(maps.Keys(k.Relays)) {
		out = append(out, k.Relays[id].Source)
	}
	return out
}

// platformKey derives the platform key from the bodies and sets it on s. It gives the one warning the import owes:
// that no key could be derived, or that the label names another platform than the key's. A family whose key names no
// image has a key of its model and board alone.
func (b *builder) platformKey(s *Store, found facts) (Warning, bool) {
	rules := b.rules()
	b.relayImages(s, found)
	k, ok := Key{}, !rules.Key.Zero()
	if img := rules.Key.Image; img.Pattern != "" {
		image, _ := b.text(found, img.Source)
		if line, channel, version, matched := img.Cut(image); matched {
			s.image, s.imaged = Image{Line: line, Channel: channel, Version: version}, true
		}
	}
	if ok {
		k.Model, ok = shaped(b.text(found, rules.Key.Model))
		ok = ok && fits(rules.Key.Model, modelShape, k.Model)
	}
	if ok {
		k.Board, ok = shaped(b.text(found, rules.Key.Board))
		ok = ok && fits(rules.Key.Board, boardShape, k.Board)
	}
	if ok = ok && (s.imaged || rules.Key.Image.Pattern == ""); ok {
		k.Line, k.Channel, k.Version = s.image.Line, s.image.Channel, s.image.Version
	}
	if !ok {
		return Warning{Kind: NoKey}, true
	}
	s.key, s.keyed = k, true
	if b.label == "" || agrees(b.label, k.Model) {
		return Warning{}, false
	}
	w := Warning{Kind: LabelDisagrees, Key: k}
	if tokenShaped(b.label) {
		w.Label = b.label
	}
	return w, true
}

// relayImages derives the version of each relayed controller its family's rule gives one, from the answer that controller
// itself gave: the BMC's answer at the same path is no evidence of it. The answer is found whatever the form of its path,
// as the member is.
func (b *builder) relayImages(s *Store, found facts) {
	for id, rule := range b.rules().Key.Relays {
		path := b.rules().Roles[rule.Role]
		r, kept := find(s.resources, path)
		if !kept {
			r, kept = find(s.resources, path+"/")
		}
		if !kept || r.Controller != answerer.ID(id) {
			continue
		}
		text, _ := found.text(path, rule.Pointer)
		if line, channel, version, ok := rule.Cut(text); ok {
			if s.relays == nil {
				s.relays = map[string]Image{}
			}
			s.relays[id] = Image{Line: line, Channel: channel, Version: version}
		}
	}
}

// text is the one string the body at the member's resource gives at its pointer.
func (b *builder) text(found facts, s profile.Source) (string, bool) {
	p, ok := b.rules().Roles[s.Role]
	if !ok {
		return "", false
	}
	return found.text(p, s.Pointer)
}

// fits says whether v is a name the member's pattern admits, or, where it has none, the shape tyto holds names to.
func fits(m profile.Source, shape *regexp.Regexp, v string) bool {
	if m.Pattern != "" {
		return m.Matches(v)
	}
	return shape.MatchString(v)
}

func shaped(v string, ok bool) (string, bool) { return v, ok && len(v) <= maxToken }

// tokenShaped says whether a label has a model's token shape, which alone lets it be shown or agree.
func tokenShaped(label string) bool { return len(label) <= maxToken && modelShape.MatchString(label) }

// agrees says whether a label names the model: the model itself, or a prefix of it that ends where a token does,
// spaces aside. A label out of a token's shape never agrees.
func agrees(label, model string) bool {
	if !tokenShaped(label) {
		return false
	}
	label, model = strings.ReplaceAll(label, " ", ""), strings.ReplaceAll(model, " ", "")
	rest, ok := strings.CutPrefix(model, label)
	return ok && (rest == "" || rest[0] == '-')
}

// Image is the parts of the BMC image's name that the family's key names, each in its strict token shape.
type Image struct{ Line, Channel, Version string }

// Key is the platform key the bodies report. Each part is shown only in its strict token shape.
type Key struct{ Model, Board, Line, Channel, Version string }
