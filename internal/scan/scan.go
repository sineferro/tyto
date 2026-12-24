// SPDX-License-Identifier: BSD-3-Clause

package scan

import (
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/identity/facts"
)

// annotations are the domains an OData annotation reads as, in a name such as Members@odata.count.
var annotations = []string{"odata.", "redfish.", "message."}

// Match is one text the scan reports, at its byte offset in the string.
type Match struct {
	At   int
	Text string
}

// Found is a Match and the matcher that found it.
type Found struct {
	Match
	Matcher string
}

// The matchers a Match names.
const (
	MAC    = facts.ShapeMAC
	IPv4   = facts.ShapeIPv4
	IPv6   = facts.ShapeIPv6
	UUID   = facts.ShapeUUID
	Hex    = facts.ShapeHex
	Base64 = "base64"
	Email  = "email"
	Crypt  = "crypt" // a crypt(5) password hash
	JWT    = "jwt"
)

func alnum(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }
func isSep(c byte) bool { return c == ':' || c == '-' }

// glued says whether the text at [i, j) continues into more letters or digits, directly or across one
// separator. An underscore is a boundary, as it is to the sweep.
func glued(v string, i, j int, seps string) bool {
	if i > 0 && alnum(v[i-1]) {
		return true
	}
	if i > 1 && strings.IndexByte(seps, v[i-1]) >= 0 && alnum(v[i-2]) {
		return true
	}
	if j < len(v) && alnum(v[j]) {
		return true
	}
	return j+1 < len(v) && strings.IndexByte(seps, v[j]) >= 0 && alnum(v[j+1])
}

// hexGroup says whether t is a group of an IPv6 address: one to four hex digits.
func hexGroup(t string) bool {
	return len(t) >= 1 && len(t) <= 4 && strings.Trim(t, "0123456789abcdefABCDEF") == ""
}

// wordStart is where the run of letters and digits that ends at e of v starts.
func wordStart(v string, e int) int {
	for e > 0 && alnum(v[e-1]) {
		e--
	}
	return e
}

// AddressTail says whether colon pairs at i of v, after a colon, are the tail of an IPv6 address rather than a
// MAC after a label: before the colon stands another colon, or a group after a colon, itself after a colon, a
// group or one character. A label (eth0, p1, Port), a word of hex digits after no colon (ab12, 2), or a label, a
// number and a colon (Port:1:, eth0:1:) make them a MAC.
func AddressTail(v string, i int) bool {
	if i < 1 || v[i-1] != ':' {
		return false
	}
	w := wordStart(v, i-1)
	if w == i-1 {
		return true
	}
	if !hexGroup(v[w:i-1]) || w == 0 || v[w-1] != ':' {
		return false
	}
	w2 := wordStart(v, w-1)
	return w2 == w-1 || w-1-w2 == 1 || hexGroup(v[w2:w-1])
}

func uniform(d string) bool { return strings.Trim(d, "0") == "" || strings.Trim(d, "f") == "" }

// pairRuns finds runs of two-digit pairs and the MAC shapes in them.
func pairRuns(v string, drawn drawnFunc, add func(int, string, string)) {
	for i := 0; i+1 < len(v); {
		if !isHex(v[i]) || !isHex(v[i+1]) || i > 0 && alnum(v[i-1]) {
			i++
			continue
		}
		j, k := i+2, 1
		for j+2 < len(v) && isSep(v[j]) && isHex(v[j+1]) && isHex(v[j+2]) {
			j, k = j+3, k+1
		}
		switch {
		case k >= 8 && (j >= len(v) || !alnum(v[j])):
			add(i, v[i:j], Hex)
		case k == 6 && (!glued(v, i, j, ":-") || i > 0 && v[i-1] == ':' && !AddressTail(v, i) && !glued(v, i, j, "") &&
			(j >= len(v) || !isSep(v[j]))):
			if d := identity.Hex(v[i:j]); !drawn(identity.MAC, d) && !uniform(d) {
				add(i, v[i:j], MAC)
			}
		}
		i = j
	}
}

func dotted(v string, drawn drawnFunc, add func(int, string, string)) {
	for i := 0; i+14 <= len(v); i++ {
		g := v[i : i+14]
		if !isHex(g[0]) || g[4] != '.' || g[9] != '.' || strings.Trim(g[:4]+g[5:9]+g[10:], "0123456789abcdefABCDEF") != "" {
			continue
		}
		if glued(v, i, i+14, ".") {
			continue
		}
		if d := identity.Hex(g); !drawn(identity.MAC, d) && !uniform(d) {
			add(i, g, MAC)
		}
	}
}

var guidWidths = [5]int{8, 4, 4, 4, 12}

// guidAt says whether a GUID's groups, joined by dashes or by underscores, start at i of v.
func guidAt(v string, i int) bool {
	if i+36 > len(v) {
		return false
	}
	g, sep := v[i:i+36], v[i+8]
	if sep != '-' && sep != '_' {
		return false
	}
	for k, w, p := 0, 0, 0; k < 5; k, p = k+1, p+w+1 {
		w = guidWidths[k]
		if strings.Trim(g[p:p+w], "0123456789abcdefABCDEF") != "" || k < 4 && g[p+w] != sep {
			return false
		}
	}
	return true
}

func uuids(v string, drawn drawnFunc, add func(int, string, string)) {
	for i := 0; i+36 <= len(v); i++ {
		g := v[i : i+36]
		if !guidAt(v, i) || glued(v, i, i+36, "-:") {
			continue
		}
		if d := identity.Hex(g); !drawn(identity.UUID, d) && !uniform(d) {
			add(i, g, UUID)
		}
	}
}

// label says whether a bare MAC starts at i after a label: two or more letters, one of them no hex digit, then any
// digits and an index in brackets, standing apart from what is before them, and a colon or an equals sign with any
// blanks around it.
func label(v string, i int) bool {
	blank := func(c byte) bool { return c == ' ' || c == '\t' }
	j := i
	for j > 0 && blank(v[j-1]) {
		j--
	}
	if j == 0 || v[j-1] != ':' && v[j-1] != '=' {
		return false
	}
	j--
	for j > 0 && blank(v[j-1]) {
		j--
	}
	if j > 0 && v[j-1] == ']' {
		k := j - 1
		for k > 0 && digit(v[k-1]) {
			k--
		}
		if k == j-1 || k == 0 || v[k-1] != '[' {
			return false
		}
		j = k - 1
	}
	for j > 0 && digit(v[j-1]) {
		j--
	}
	end, nonHex := j, false
	for j > 0 && (v[j-1] >= 'a' && v[j-1] <= 'z' || v[j-1] >= 'A' && v[j-1] <= 'Z') {
		j--
		nonHex = nonHex || !isHex(v[j])
	}
	return end-j >= 2 && nonHex && (j == 0 || !alnum(v[j-1]))
}

// hexRuns finds runs of 32 or more hex digits, and bare MACs: runs of exactly 12 holding a letter and a digit.
func hexRuns(v string, drawn drawnFunc, add func(int, string, string)) {
	for i := 0; i < len(v); {
		if !isHex(v[i]) {
			i++
			continue
		}
		j := i
		for j < len(v) && isHex(v[j]) {
			j++
		}
		run := v[i:j]
		switch {
		case len(run) == 12 && label(v, i) && (j >= len(v) || !alnum(v[j])):
			if d := identity.Hex(run); !drawn(identity.MAC, d) && !uniform(d) && strings.Trim(run, "0123456789") != "" {
				add(i, run, MAC)
			}
		case glued(v, i, j, "-:"):
		case len(run) >= 32 && !drawn(identity.Serial, run):
			add(i, run, Hex)
		case len(run) == 12 && strings.ContainsAny(run, "0123456789") && strings.Trim(run, "0123456789") != "":
			if d := identity.Hex(run); !drawn(identity.MAC, d) && !uniform(d) {
				add(i, run, MAC)
			}
		}
		i = j
	}
}

func kept(a netip.Addr) bool { return identity.Kept(a) || identity.DrawnAddr(a) }

func digit(c byte) bool { return c >= '0' && c <= '9' }

// quad reads a dotted quad, zero-padded octets included.
func quad(t string) (netip.Addr, bool) {
	var b [4]byte
	parts := strings.Split(t, ".")
	if len(parts) != 4 {
		return netip.Addr{}, false
	}
	for k, p := range parts {
		n := 0
		for _, c := range []byte(p) {
			n = 10*n + int(c-'0')
		}
		if p == "" || len(p) > 3 || n > 255 {
			return netip.Addr{}, false
		}
		b[k] = byte(n)
	}
	return netip.AddrFrom4(b), true
}

func ipv4(v string, add func(int, string, string)) {
	for i := 0; i < len(v); {
		if !digit(v[i]) {
			i++
			continue
		}
		j := i
		for j < len(v) && (digit(v[j]) || v[j] == '.' && j+1 < len(v) && digit(v[j+1])) {
			j++
		}
		if t := v[i:j]; strings.Count(t, ".") == 3 && len(t) <= 15 {
			left := i > 0 && (alnum(v[i-1]) || v[i-1] == '.' && i > 1 && digit(v[i-2]))
			right := j < len(v) && alnum(v[j])
			if a, ok := quad(t); ok && !left && !right && !kept(a) {
				add(i, t, IPv4)
			}
		}
		i = j
	}
}

func isPairGroups(t string) bool {
	groups := strings.Split(t, ":")
	if len(groups) < 8 {
		return false
	}
	for _, g := range groups {
		if len(g) != 2 || !isHex(g[0]) || !isHex(g[1]) {
			return false
		}
	}
	return true
}

func ipv6(v string, add func(int, string, string)) {
	for i := 0; i < len(v); {
		if !isHex(v[i]) && v[i] != ':' {
			i++
			continue
		}
		j := i
		for j < len(v) && (isHex(v[j]) || v[j] == ':' || v[j] == '.') {
			j++
		}
		t := v[i:j]
		if strings.Count(t, ":") >= 2 && (i == 0 || !alnum(v[i-1])) && (j >= len(v) || !alnum(v[j])) {
			start := i
			for strings.HasPrefix(t, ":") && !strings.HasPrefix(t, "::") {
				t, start = t[1:], start+1
			}
			t = strings.TrimRight(t, ".")
			if strings.HasSuffix(t, ":") && !strings.HasSuffix(t, "::") {
				t = t[:len(t)-1]
			}
			if a, err := netip.ParseAddr(t); err == nil && !isPairGroups(t) && !kept(a.Unmap()) {
				add(start, t, IPv6)
			}
		}
		i = j
	}
}

func base64Runs(v string, path bool, drawn drawnFunc, add func(int, string, string)) {
	in := func(c byte, slash bool) bool { return alnum(c) || c == '+' || c == '=' || c == '/' && slash }
	test := func(i, j int) {
		var up, low, dig bool
		for _, c := range []byte(v[i:j]) {
			up, low, dig = up || c >= 'A' && c <= 'Z', low || c >= 'a' && c <= 'z', dig || digit(c)
		}
		if j-i >= 40 && up && low && dig {
			add(i, v[i:j], Base64)
		}
	}
	// A marked hex pseudonym keeps its original's case, so it is cut out of a run and what is left is tested.
	segment := func(i, j int) {
		for k := i; k < j; k++ {
			e := k
			for e < j && alnum(v[e]) {
				e++
			}
			if e-k >= 32 && drawn(identity.Serial, v[k:e]) && strings.Trim(v[k:e], "0123456789abcdefABCDEF") == "" {
				test(i, k)
				i = e
			}
			k = e
		}
		test(i, j)
	}
	paths := newRedfishPaths(v)
	for i := 0; i < len(v); {
		if !in(v[i], !path) {
			i++
			continue
		}
		j := i
		for j < len(v) && in(v[j], !path) {
			j++
		}
		// A run in a token that holds a Redfish path is read as a path: each of its segments is tested alone.
		if path || !paths.holds(i, j) {
			segment(i, j)
		} else {
			for k := i; k < j; {
				e := j
				if x := strings.IndexByte(v[k:j], '/'); x >= 0 {
					e = k + x
				}
				segment(k, e)
				k = e + 1
			}
		}
		i = j
	}
}

// cryptHash is a hash as crypt(5) writes one: its method, one or two fields of rounds, cost and salt, and a digest of 22
// characters at least, its slashes escaped or not, as JSON may write them. jwt is a token of three parts, the first a
// JSON object's base64.
var (
	cryptHash = regexp.MustCompile(`\$(?:[1567]|2[abxy]?|g?y)\$(?:[^\s$"]{0,64}\$){1,2}[./\\0-9A-Za-z]{22,}`)
	jwt       = regexp.MustCompile(`eyJ[0-9A-Za-z_-]{8,}\.[0-9A-Za-z_-]{4,}\.[0-9A-Za-z_-]{16,}`)
)

// secretShapes finds the credentials that say by their form alone what they are.
func secretShapes(v string, add func(int, string, string)) {
	if strings.Count(v, "$") >= 3 {
		for _, m := range cryptHash.FindAllStringIndex(v, -1) {
			add(m[0], v[m[0]:m[1]], Crypt)
		}
	}
	if strings.Contains(v, "eyJ") {
		for _, m := range jwt.FindAllStringIndex(v, -1) {
			add(m[0], v[m[0]:m[1]], JWT)
		}
	}
}

// nextUnderscore is the offset of the underscore after the one at i in v, or -1.
func nextUnderscore(v string, i int) int {
	if j := strings.IndexByte(v[i+1:], '_'); j >= 0 {
		return i + 1 + j
	}
	return -1
}

const redfishRoot = "/redfish/v1/"

// redfishPaths says of runs taken left to right whether each is part of a Redfish path. It reads the text once
// however many the runs: looking back from each takes quadratic time.
type redfishPaths struct {
	v string
	// from is where the path bytes that end at at start, and next the first redfishRoot at or after from.
	at, from, next int
	read           int // the bytes read, which a test holds to the text's length
}

func newRedfishPaths(v string) *redfishPaths { return &redfishPaths{v: v, next: -1} }

// holds says whether path characters alone join v[i:j] to a redfishRoot before it or in it.
func (p *redfishPaths) holds(i, j int) bool {
	for ; p.at < i; p.at++ {
		p.read++
		if !pathByte(p.v[p.at]) {
			p.from = p.at + 1
		}
	}
	if p.next < p.from {
		k := strings.Index(p.v[p.from:], redfishRoot)
		if k < 0 {
			k = len(p.v) - p.from
		}
		p.next = p.from + k
		p.read += k
	}
	// Of the bytes a run holds, + and = alone are none of a path's.
	return p.next+len(redfishRoot) <= j && !strings.ContainsAny(p.v[max(p.next, i):j], "+=")
}

// pathByte says whether a byte is one a Redfish path is written in; + and =, which base64 holds, are not.
func pathByte(c byte) bool { return alnum(c) || strings.IndexByte("/_-.~%", c) >= 0 }

// Text is what the residual scan reports in one string, every occurrence, in order of offset; path marks a
// Redfish path, in which base64 runs end at a slash. A tree's own exemptions, its regenerated certificates,
// are not applied.
func Text(v string, path bool) []Match {
	all := Matched(v, path)
	out := make([]Match, 0, len(all))
	for _, f := range all {
		if len(out) == 0 || out[len(out)-1] != f.Match {
			out = append(out, f.Match)
		}
	}
	return out
}

// Matched is Text with each match's matcher; a text two matchers find is given once for each.
func Matched(v string, path bool) []Found { return matched(v, path, identity.Class.Drawn) }

// Raw is Matched for input no pseudonym was written into: a text in a marked pseudonym's form is reported, as an
// original that happens to carry the marker. Reserved addresses and .invalid names, which name no one, are not.
func Raw(v string, path bool) []Found {
	return matched(v, path, func(identity.Class, string) bool { return false })
}

// drawnFunc says whether a text is in the marked form of a class's pseudonyms, so the scan leaves it.
type drawnFunc func(identity.Class, string) bool

func matched(v string, path bool, drawn drawnFunc) []Found {
	var found []Found
	add := func(at int, t, m string) { found = append(found, Found{Match{at, t}, m}) }
	pairRuns(v, drawn, add)
	dotted(v, drawn, add)
	uuids(v, drawn, add)
	hexRuns(v, drawn, add)
	ipv4(v, add)
	ipv6(v, add)
	base64Runs(v, path, drawn, add)
	secretShapes(v, add)
	for _, a := range addresses(v) {
		domain := strings.ToLower(v[a.domain:a.end])
		if !drawnAddress(v[a.start:a.domain-1], domain) && !slices.ContainsFunc(annotations, func(p string) bool {
			return strings.HasPrefix(domain, p)
		}) {
			add(a.start, v[a.start:a.end], Email)
		}
	}
	slices.SortStableFunc(found, func(a, b Found) int { return a.At - b.At })
	found = slices.CompactFunc(found, func(a, b Found) bool { return a == b })
	// A group of a GUID written with underscores, which do not glue, is no MAC, a pseudonym's group included.
	var guids []int
	for i := strings.IndexByte(v, '_'); i >= 0; i = nextUnderscore(v, i) {
		if i >= 8 && guidAt(v, i-8) {
			guids = append(guids, i-8)
		}
	}
	return slices.DeleteFunc(found, func(f Found) bool {
		return f.Matcher == MAC && slices.ContainsFunc(guids, func(g int) bool { return g <= f.At && f.At+len(f.Text) <= g+36 })
	})
}

var drawnLabel = regexp.MustCompile(`^(host|dom|user)-[0-9a-f]{8}$`)

// drawnAddress says whether an e-mail address is a pseudonym's: its local part and every label but the final
// "invalid" drawn forms, so an original left beside a drawn domain is still reported.
func drawnAddress(local, domain string) bool {
	labels, ok := strings.CutSuffix(domain, ".invalid")
	if !ok || !drawnLabel.MatchString(strings.ToLower(local)) {
		return false
	}
	for l := range strings.SplitSeq(labels, ".") {
		if !drawnLabel.MatchString(l) {
			return false
		}
	}
	return true
}

// address is the span of an e-mail match: its local part from start, its domain from domain, and its end.
type address struct{ start, domain, end int }

func isLocal(c byte) bool {
	return alnum(c) || c == '.' || c == '_' || c == '%' || c == '+' || c == '-'
}
func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// addresses are the e-mail matches in v, left to right and without overlap: a run of local characters, an @, and a
// domain of letters, digits, dots and hyphens that ends in a dot and letters. The local run reaches back no
// further than the previous match's end, and the domain is as long as it can be. The regexp this replaced was most of
// the scan's time on large texts; this finds the same matches for less per byte.
func addresses(v string) []address {
	var out []address
	last := 0
	for at := strings.IndexByte(v, '@'); at >= 0; {
		from := at + 1
		start := at
		for start > last && isLocal(v[start-1]) {
			start--
		}
		if end := domainEnd(v, at+1); start < at && end > 0 {
			out = append(out, address{start, at + 1, end})
			last, from = end, end
		}
		next := strings.IndexByte(v[from:], '@')
		if next < 0 {
			break
		}
		at = from + next
	}
	return out
}

// domainEnd is where the domain at v[from:] ends, or -1 when it holds no dot followed by a letter with at least one
// character before that dot. The dot taken is the last one that a letter follows, and every letter after it belongs to the
// domain.
func domainEnd(v string, from int) int {
	end := from
	for end < len(v) && (alnum(v[end]) || v[end] == '.' || v[end] == '-') {
		end++
	}
	for dot := end - 2; dot > from; dot-- {
		if v[dot] == '.' && isLetter(v[dot+1]) {
			end = dot + 2
			for end < len(v) && isLetter(v[end]) {
				end++
			}
			return end
		}
	}
	return -1
}
