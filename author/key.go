// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"maps"
	"slices"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/rfbody"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
)

// miss is what a family's key cannot read of a capture: the place in the family whose rule would read it, and what keeps
// the rule from reading it, in fixed words.
type miss struct{ at, why string }

// unread is what a tree must be keyed by that the family's key cannot read of the capture: the BMC's image, where the key
// reads one, and the level of each relayed controller that answered. Scaffold refuses a capture with any and gaps lists
// each, by this one reading, so that the two cannot disagree. It is read once a capture.
func (o *opened) unread() []miss {
	if !o.keyRead {
		o.misses, o.keyRead = unreadOf(o), true
	}
	return o.misses
}

func unreadOf(o *opened) []miss {
	s := o.store
	rules := o.rules()
	var out []miss
	if k := rules.Key.Image; k.Pattern != "" {
		if img, ok := s.Image(); !ok || img.Version == "" {
			out = append(out, miss{"/key/image", whyUnread(s, rules.Roles[k.Role], k, "")})
		}
	}
	for _, id := range answeredRelays(s) {
		if img, ok := s.RelayImage(id); ok && img.Version != "" {
			continue
		}
		// Where the family has no rule for the controller, a proposal draws one, and there is no why.
		why := ""
		if rule, ok := rules.Key.Relays[id]; ok {
			why = whyUnread(s, rules.Roles[rule.Role], rule, id)
		}
		out = append(out, miss{"/key/relays/" + id, why})
	}
	return out
}

// answeredRelays are the controllers other than the BMC that answered in the capture, by id, in order. A body strict JSON
// refuses is an answer, as a start counts it, though nothing is read of it.
func answeredRelays(s *importer.Store) []string {
	ids := map[string]bool{}
	for _, r := range s.Resources() {
		if c := ownerOf(r); c != string(answerer.BMC) && capdir.ValidFamily(c) {
			ids[c] = true
		}
	}
	return slices.Sorted(maps.Keys(ids))
}

// memberAt is the member at path, found whatever the form of its path, as the importer finds a key's member: a bare form
// that failed beside a slashed one that answered is still the member the key reads.
func memberAt(s *importer.Store, path string) (importer.Resource, bool) {
	r, ok := s.Resource(path)
	if !ok {
		r, ok = s.Resource(path + "/")
	}
	return r, ok
}

// whyUnread says what keeps rule from reading a name of the member at path, which controller id must have answered where
// it is a relay's.
func whyUnread(s *importer.Store, path string, rule profile.ImageSource, id string) string {
	r, ok := memberAt(s, path)
	switch {
	case !ok || r.Defect != "":
		return "the capture holds no answer at the member the key reads"
	case id != "" && r.Controller != answerer.ID(id):
		return "the capture holds no answer of this controller at the member the key reads: another answered it"
	}
	f, err := rfbody.Fields(r.Body, rule.Pointer)
	if err != nil || f[rule.Pointer].Count != 1 || !f[rule.Pointer].IsText {
		return "the member the key reads gives no one text at its pointer"
	}
	return uncut
}

// uncut is why a key cannot read a member that gives one text: its pattern does not cut it.
const uncut = "the key's pattern does not cut the name the member gives: write one that does"

// memberKey names the text the member at path and pointer gives, as relay id answered it.
func memberKey(id, path, pointer string) string { return id + " " + path + "#" + pointer }

// memberText is the one text the member at path and pointer gives, where relay id answered it and it is no longer than a
// key's pattern cuts.
func memberText(s *importer.Store, id, path, pointer string) (string, bool) {
	r, ok := memberAt(s, path)
	if !ok || r.Defect != "" || r.Controller != answerer.ID(id) {
		return "", false
	}
	f, err := rfbody.Fields(r.Body, pointer)
	return f[pointer].Text, err == nil && f[pointer].Count == 1 && f[pointer].IsText && len(f[pointer].Text) <= imageBytes
}

// relayTexts are the texts a capture's relays give at the members a relay's level may be cut from, by memberKey: those
// the family's key reads, and those a proposal draws a rule over.
func relayTexts(s *importer.Store, rules profile.CaptureRules) map[string]string {
	out := map[string]string{}
	for _, id := range answeredRelays(s) {
		var members [][2]string
		if rule, ok := rules.Key.Relays[id]; ok {
			members = append(members, [2]string{rules.Roles[rule.Role], rule.Pointer})
		}
		members = append(members, levelMembers(s, id)...)
		for _, m := range members {
			if t, ok := memberText(s, id, m[0], m[1]); ok {
				out[memberKey(id, m[0], m[1])] = t
			}
		}
	}
	return out
}
