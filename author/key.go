// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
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
	rules := o.table.Rules[s.Family()]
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
		if c := string(cmp.Or(r.Controller, answerer.BMC)); c != string(answerer.BMC) && roost.ValidID(c) {
			ids[c] = true
		}
	}
	return slices.Sorted(maps.Keys(ids))
}

// whyUnread says what keeps rule from reading a name of the member at path, which controller id must have answered where
// it is a relay's. The member is found whatever the form of its path, as the importer finds a key's member: a bare form
// that failed beside a slashed one that answered is still the member the key reads.
func whyUnread(s *importer.Store, path string, rule profile.ImageSource, id string) string {
	r, ok := s.Resource(path)
	if !ok {
		r, ok = s.Resource(path + "/")
	}
	switch {
	case !ok || r.Defect != "":
		return "the capture holds no answer at the member the key reads"
	case id != "" && r.Controller != answerer.ID(id):
		return "the capture holds no answer of this controller at the member the key reads: another answered it"
	}
	f, err := redfish.Fields(r.Body, rule.Pointer)
	if err != nil || f[rule.Pointer].Count != 1 || !f[rule.Pointer].IsText {
		return "the member the key reads gives no one text at its pointer"
	}
	return uncut
}

// uncut is why a key cannot read a member that gives one text: its pattern does not cut it.
const uncut = "the key's pattern does not cut the name the member gives: write one that does"

// The judgements of a relay's names no pattern is fitted to.
const (
	differs = "the names the member gives differ between the captures in a word no dotted version explains, so none " +
		"is proposed: write the pattern by hand"
	unitsOwn = "a word of the name the member gives may be a unit's own, as a serial is, and is not proposed as the " +
		"version: write the pattern by hand"
	noWord = "no word of the name the member gives reads as a version: write the pattern by hand"
)

// The words a level is cut from: a name's runs of the characters a token holds, parted by any other.
const (
	wordChars = `[A-Za-z0-9._-]`
	wordParts = `[^A-Za-z0-9._-]`
	levelWord = `[A-Za-z0-9][A-Za-z0-9._-]{0,63}`
	// maxWords is the most words into a name a fitted pattern reaches for its level.
	maxWords = 16
	// dotted is a version as firmware names its levels, numbers parted by dots, set apart in a word by letters, dashes
	// or underscores.
	dotted = `[0-9]{1,16}(?:\.[0-9]{1,16}){1,8}`
)

var (
	nameWord  = regexp.MustCompile(wordChars + `+`)
	inWord    = regexp.MustCompile(`(?:^|[A-Za-z_-])(` + dotted + `)(?:$|[A-Za-z_-])`)
	dottedRun = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)+`)
	digit     = regexp.MustCompile(`[0-9]`)
	// serial is a part of a word shaped as a unit's own id: letters beside four digits or more, or six digits alone.
	serial = regexp.MustCompile(`^(?:[A-Za-z]+[0-9]{4,}[A-Za-z0-9]*|[0-9]*[A-Za-z][A-Za-z0-9]*[0-9]{4,}|[0-9]{6,})$`)
)

// unitsWord says whether a word may be a unit's own, as a serial or a date stamp is, rather than a level its firmware
// shares with every unit: a part of it, between dots, dashes and underscores, is shaped as one.
func unitsWord(w string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(w, func(r rune) bool { return r == '.' || r == '-' || r == '_' }),
		serial.MatchString)
}

// fitted is a pattern for src, a relay's member, that cuts a level from each of names, the texts the member gives in the
// captures, and the judgement it leaves. Tried in turn: src's own pattern with its version widened to any word, as the
// family's words around it are the family's; the whole name; a word of the name with a digit, a dotted one first. A
// pattern is held only where it cuts each name to a token a set can be named by that is no unit's own, and to one level
// for them all but where they differ in a version: one place of the names holding a dotted word in each, as firmware
// names its levels, which each capture's level is then cut from. Names that differ in a word that may be a unit's own,
// as a serial is, or in a word no such version explains, get none, which word is the level being the characteriser's
// call; so does a name no pattern holds for, the pattern then being "".
func fitted(src profile.Source, names []string) (string, string) {
	if len(names) == 0 {
		return "", "no member the controller answered gives one text: write the pattern by hand"
	}
	versions, cut, why := differing(names)
	if why != "" {
		return "", why
	}
	why = noWord
	holds := func(pattern string) bool {
		src.Pattern = pattern
		rule, err := profile.ImageSource{Source: src}.Ready()
		if err != nil {
			return false
		}
		var first string
		for i, n := range names {
			_, _, level, ok := rule.Cut(n)
			switch {
			case !ok || level == "":
				return false
			case unitsWord(level):
				why = unitsOwn
				return false
			case cut && level != versions[i]:
				return false
			case versions != nil && i > 0 && (level == first) != (versions[i] == versions[0]):
				return false
			case versions == nil && i > 0 && level != first:
				why = differs
				return false
			}
			if i == 0 {
				first = level
			}
		}
		return true
	}
	if w, ok := widened(src.Pattern); ok && holds(w) {
		return w, "the family's pattern is kept, its version widened to any word: narrow it to the versions the member gives"
	}
	if cut {
		for _, k := range wordOrder(names) {
			if p := dottedWord(k); holds(p) {
				return p, dottedSaid(k)
			}
		}
	}
	if holds(versionPattern) {
		return versionPattern, "the pattern takes the whole name as the version: cut it shorter where the name holds more"
	}
	for _, k := range wordOrder(names) {
		if p := nthWord(k); holds(p) {
			return p, fmt.Sprintf("the pattern cuts word %d of the name as the version: check it is the firmware's version",
				k+1)
		}
	}
	return "", why
}

// dottedSaid is the judgement on the pattern that cuts the dotted version in word k of a name.
func dottedSaid(k int) string {
	return fmt.Sprintf("the pattern cuts the dotted version in word %d of the name as the version: check it is the "+
		"firmware's version", k+1)
}

// fittedImage is fitted for the BMC's image, whose name may hold a stamp of its build beside its version: where that
// alone keeps a pattern from names that do not differ, the one dotted version in a word of them is cut. Of names that
// differ it would read two builds as one.
func fittedImage(src profile.Source, names []string) (string, string) {
	pattern, why := fitted(src, names)
	if pattern != "" || why != unitsOwn {
		return pattern, why
	}
	if versions, _, differ := differing(names); versions != nil || differ != "" {
		return "", why
	}
	for _, k := range wordOrder(names) {
		src.Pattern = dottedWord(k)
		rule, err := profile.ImageSource{Source: src}.Ready()
		if err != nil || slices.ContainsFunc(names, func(n string) bool {
			_, _, version, _ := rule.Cut(n)
			word := nameWord.FindAllString(n, k+1)[k]
			return version == "" || unitsWord(version) || len(dottedRun.FindAllString(word, 2)) != 1
		}) {
			continue
		}
		return src.Pattern, dottedSaid(k)
	}
	return "", why
}

// differing is how names differ in their words with a digit: not at all, nil; in one place holding a dotted word in each
// that is no unit's own, a version, that word of each, or the dotted version in it where those tell the names apart as
// the words do, which cut says; else why no pattern is fitted to them, a unit's own where a word that differs may be one.
// A word whose dotted versions are alike where it is not, as 1.2-rc1 and 1.2-rc2 are, is the version whole; so is one
// with another prefix or more than one dotted version.
func differing(names []string) (versions []string, cut bool, why string) {
	in := map[string]int{}
	words := make([][]string, len(names))
	for i, n := range names {
		words[i] = nameWord.FindAllString(n, -1)
		for _, w := range slices.Compact(slices.Sorted(slices.Values(words[i]))) {
			in[w]++
		}
	}
	differ := false
	for w, n := range in {
		switch {
		case n == len(names) || !digit.MatchString(w):
		case unitsWord(w):
			return nil, false, unitsOwn
		default:
			differ = true
		}
	}
	if !differ {
		return nil, false, ""
	}
	if slices.ContainsFunc(words, func(w []string) bool { return len(w) != len(words[0]) }) {
		return nil, false, differs
	}
	var places []int
	for k := range words[0] {
		if slices.ContainsFunc(words, func(w []string) bool { return w[k] != words[0][k] }) {
			places = append(places, k)
		}
	}
	k := places[0]
	if len(places) != 1 || slices.ContainsFunc(words, func(w []string) bool {
		return !strings.Contains(w[k], ".") || !digit.MatchString(w[k])
	}) {
		return nil, false, differs
	}
	// The version alone is the level only where it is the one dotted version of each word and what comes before it is
	// alike in all of them: a prefix that differs may name another product, and a second version, as a date stamp
	// beside it is, may be the one that tells builds apart.
	var whole, runs []string
	for _, w := range words {
		whole = append(whole, w[k])
	}
	prefix := ""
	for i, w := range words {
		m := inWord.FindStringSubmatchIndex(w[k])
		if m == nil || len(dottedRun.FindAllString(w[k], 2)) != 1 || i > 0 && w[k][:m[2]] != prefix {
			return whole, false, ""
		}
		prefix = w[k][:m[2]]
		runs = append(runs, w[k][m[2]:m[3]])
	}
	for i := range runs {
		for j := range i {
			if (runs[i] == runs[j]) != (whole[i] == whole[j]) {
				return whole, false, ""
			}
		}
	}
	return runs, !slices.Equal(runs, whole), ""
}

// nthWord is the pattern whose version is word k of a name, counted from 0.
func nthWord(k int) string {
	return wordParts + "*(?:" + wordChars + "+" + wordParts + "+){" + strconv.Itoa(k) + "}" + versionPattern + "(?:" +
		wordParts + ".*)?"
}

// dottedWord is the pattern whose version is the first dotted version in word k of a name, counted from 0.
func dottedWord(k int) string {
	return "^" + wordParts + "*(?:" + wordChars + "+" + wordParts + "+){" + strconv.Itoa(k) + "}(?:" + wordChars +
		"*?[A-Za-z_-])?(?P<version>" + dotted + ")(?:[A-Za-z_-]" + wordChars + "*)?(?:" + wordParts + ".*)?$"
}

// wordOrder are the places of the words that every one of names holds a digit at, in the order they are tried: those
// that hold a dot, as a level often does, then the rest, each by place.
func wordOrder(names []string) []int {
	n := maxWords
	words := make([][]string, len(names))
	for i, name := range names {
		words[i] = nameWord.FindAllString(name, maxWords)
		n = min(n, len(words[i]))
	}
	var dotted, rest []int
	for k := range n {
		switch {
		case slices.ContainsFunc(words, func(w []string) bool { return !digit.MatchString(w[k]) }):
		case strings.Contains(words[0][k], "."):
			dotted = append(dotted, k)
		default:
			rest = append(rest, k)
		}
	}
	return append(dotted, rest...)
}

// widened is pattern with what its version group matches made any word, and whether it has such a group. The group's end
// is found as the expression reads it, past escapes and character classes; what is made of a pattern it misreads is no
// pattern that cuts, which fitted tries before it holds it.
func widened(pattern string) (string, bool) {
	for _, open := range []string{"(?P<version>", "(?<version>"} {
		start := strings.Index(pattern, open)
		if start < 0 {
			continue
		}
		depth, class := 1, false
		for i := start + len(open); i < len(pattern); i++ {
			switch c := pattern[i]; {
			case c == '\\':
				i++
			case class:
				class = c != ']'
			case c == '[':
				class = true
				i += len(pattern[i+1:]) - len(strings.TrimPrefix(strings.TrimPrefix(pattern[i+1:], "^"), "]"))
			case c == '(':
				depth++
			case c == ')':
				if depth--; depth == 0 {
					return pattern[:start+len(open)] + levelWord + pattern[i:], true
				}
			}
		}
	}
	return "", false
}

// memberKey names the text the member at path and pointer gives, as relay id answered it.
func memberKey(id, path, pointer string) string { return id + " " + path + "#" + pointer }

// memberText is the one text the member at path and pointer gives, where relay id answered it, found whatever the form
// of its path.
func memberText(s *importer.Store, id, path, pointer string) (string, bool) {
	r, ok := s.Resource(path)
	if !ok {
		r, ok = s.Resource(path + "/")
	}
	if !ok || r.Defect != "" || r.Controller != answerer.ID(id) {
		return "", false
	}
	f, err := redfish.Fields(r.Body, pointer)
	return f[pointer].Text, err == nil && f[pointer].Count == 1 && f[pointer].IsText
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
