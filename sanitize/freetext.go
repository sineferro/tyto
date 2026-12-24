// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/scan"
)

// maxPartition is the bytes after an HD( in which its closing parenthesis, and so its GUID, must stand.
const maxPartition = 256

var (
	macArg   = regexp.MustCompile(`(?i)mac *\( *([0-9a-f]{12}) *[,)]`)
	macLabel = regexp.MustCompile(`([A-Za-z]{2,}[0-9]*)(?:\[[0-9]+\])?[ \t]*[:=][ \t]*((?:[0-9A-Fa-f]{2}[:-]){5}[0-9A-Fa-f]{2}|` +
		`[0-9A-Fa-f]{4}\.[0-9A-Fa-f]{4}\.[0-9A-Fa-f]{4}|[0-9A-Fa-f]{12})`)
	macPairs = regexp.MustCompile(`(?:[0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}|(?:[0-9A-Fa-f]{2}-){5}[0-9A-Fa-f]{2}`)
)

// apart says whether the pairs at [i, j) of v, joined by their own separator, continue into no letter or digit,
// directly or across that separator, and are no tail or head of an IPv6 address.
func apart(v string, i, j int) bool {
	sep := v[i+2]
	before := i == 0 || !alnum(v[i-1]) && (v[i-1] != sep || i < 2 || !alnum(v[i-2]) && v[i-2] != ':' ||
		sep == ':' && !scan.AddressTail(v, i))
	after := j >= len(v) || !alnum(v[j]) && (v[j] != sep || j+1 >= len(v) || !alnum(v[j+1]) && sep != ':')
	return before && after
}

// labelled is each MAC after a label: two or more letters, one of them no hex digit, standing apart from what is
// before them, a colon or an equals sign and any spaces, then twelve hex digits or six pairs, whatever their digits.
func labelled(v string) []string {
	var out []string
	for _, m := range macLabel.FindAllStringSubmatchIndex(v, -1) {
		label, end := v[m[2]:m[3]], m[5]
		if m[2] > 0 && alnum(v[m[2]-1]) || strings.Trim(label, "0123456789abcdefABCDEF") == "" || end < len(v) &&
			(alnum(v[end]) || strings.IndexByte(":-.", v[end]) >= 0 && end+1 < len(v) && alnum(v[end+1])) {
			continue
		}
		out = append(out, v[m[4]:m[5]])
	}
	return out
}

// memberOf is the name of the member a string at path is the value of, or an element of.
func memberOf(path []string, index []bool) string {
	for i := len(path) - 1; i >= 0; i-- {
		if i < len(index) && !index[i] {
			return path[i]
		}
	}
	return ""
}

// shapeMember says whether a member holds text a device path or boot option is written in, which is read for the
// shapes it holds.
func shapeMember(name string) bool {
	n := strings.ToLower(name)
	n = n[strings.LastIndexByte(n, '.')+1:]
	return n == "displayname" || n == "uefidevicepath" || strings.HasPrefix(n, "bootoption")
}

// oemLeaf adds the names of a JSON body's OEM namespaces, the members of its Oem objects, to oem.
func oemLeaf(oem map[string]bool, body []byte) func(rules.Leaf) error {
	return func(s rules.Leaf) error {
		if n := len(s.Names); s.Name && n > 1 && s.Names[n-2] == "Oem" && len(oem) < maxMembers {
			oem[rules.Unquote(body[s.Start:s.End])] = true
		}
		return nil
	}
}

// bootOrder says whether a member holds boot-order strings, where a MAC is written as twelve bare hex digits.
func bootOrder(name string) bool {
	n := strings.ToLower(name)
	return n[strings.LastIndexByte(n, '.')+1:] == "bootorder"
}

// bareMACs is each run of twelve hex digits, a hex letter among them, standing apart from letters and digits as the
// sweep reads them, so each one collected is one the sweep replaces. A group of a GUID, whatever is glued to it, is no MAC.
func bareMACs(v string) []identity.Original {
	var out []identity.Original
	for _, word := range strings.FieldsFunc(v, func(r rune) bool { return !wordRune(r) && r != '-' }) {
		groups := strings.Split(word, "-")
		guid := make([]bool, len(groups))
		for k := 0; k+5 <= len(groups); k++ {
			if guidForm.MatchString(strings.Join(groups[k:k+5], "-")) {
				for g := k; g < k+5; g++ {
					guid[g] = true
				}
			}
		}
		for k, tok := range groups {
			if !guid[k] && len(tok) == 12 && strings.Trim(tok, "0123456789abcdefABCDEF") == "" &&
				strings.ContainsAny(tok, "abcdefABCDEF") {
				out = append(out, identity.Original{Class: identity.MAC, Value: tok})
			}
		}
	}
	return out
}

// guidForm is a GUID with its hyphens and nothing around it.
var guidForm = regexp.MustCompile(`^[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}$`)

// freeText is the MACs, IPv4 addresses and partition GUIDs in a text a shape member or a URL holds.
func freeText(v string) []identity.Original {
	var out []identity.Original
	for _, m := range scan.Matched(v, false) {
		switch m.Matcher {
		case scan.MAC:
			// Colon pairs are an IPv6 address's when a group of one stands before them or a colon after them.
			end := m.At + len(m.Text)
			if !strings.Contains(m.Text, ":") || !scan.AddressTail(v, m.At) &&
				(end == len(v) || v[end] != ':') {
				out = append(out, identity.Original{Class: identity.MAC, Value: m.Text})
			}
		case scan.IPv4:
			if plain, ok := identity.Unpad(m.Text); ok {
				out = append(out, identity.Original{Class: identity.IP, Value: plain})
			}
		}
	}
	// Six pairs are a MAC whatever their fourth octet, which the scan alone takes for a pseudonym's.
	// A match glued to what is before it may hide one that starts inside it, so the search goes on there.
	for at := 0; at < len(v); {
		loc := macPairs.FindStringIndex(v[at:])
		if loc == nil {
			break
		}
		i, j := at+loc[0], at+loc[1]
		if !apart(v, i, j) {
			at = i + 1
			continue
		}
		out = append(out, identity.Original{Class: identity.MAC, Value: v[i:j]})
		at = j
	}
	for _, m := range macArg.FindAllStringSubmatch(v, -1) {
		out = append(out, identity.Original{Class: identity.MAC, Value: m[1]})
	}
	for _, mac := range labelled(v) {
		out = append(out, identity.Original{Class: identity.MAC, Value: mac})
	}
	for at := 0; ; {
		i := strings.Index(v[at:], "HD(")
		if i < 0 {
			break
		}
		i += at
		at = i + len("HD(")
		window := v[at:min(len(v), i+maxPartition)]
		end := strings.IndexByte(window, ')')
		if end < 0 {
			continue
		}
		if args := strings.Split(window[:end], ","); len(args) >= 3 && guidForm.MatchString(strings.TrimSpace(args[2])) {
			out = append(out, identity.Original{Class: identity.UUID, Value: strings.TrimSpace(args[2])})
		}
	}
	return out
}

func decoded(s string) string {
	if d, err := url.PathUnescape(s); err == nil {
		return d
	}
	return s
}

// hostOriginal is the original a host names: an address, or a name; none for a host that is neither.
func hostOriginal(h string) (identity.Original, bool) {
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	if h == "" {
		return identity.Original{}, false
	}
	if a, _, _, ok := identity.ParseAddr(h); ok {
		if identity.Kept(a) {
			return identity.Original{}, false
		}
		return identity.Original{Class: identity.IP, Value: h}, true
	}
	if strings.Trim(h, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.") != "" ||
		!strings.ContainsAny(h, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") || rules.PublicHost(h) {
		return identity.Original{}, false
	}
	return identity.Original{Class: identity.Name, Value: h}, true
}

// hostPort is a host with no port, brackets of an IPv6 address kept.
func hostPort(a string) string {
	if strings.HasPrefix(a, "[") {
		if j := strings.IndexByte(a, ']'); j > 0 {
			return a[:j+1]
		}
		return a
	}
	if i := strings.LastIndexByte(a, ':'); i >= 0 && strings.Count(a, ":") == 1 {
		return a[:i]
	}
	return a
}

// The kinds of a URL's parts.
const (
	partHost = iota
	partUser
	partPassword
	partQuery // a value of a query, fragment or path parameter
)

// urlPart is one part of a URL in a text: its span there and its kind.
type urlPart struct{ at, end, kind int }

const (
	blanks = " \t\r\n"
	// tokenStart are the bytes after which a share, export or relative form may start.
	tokenStart = blanks + "\"'(<[=,;"
	// hostEnd are the bytes that end a host written in text, past the URL's own terminators.
	hostEnd = "),;]"
	// stops end a URL's text wherever they stand: quotes, brackets and the escape of a text holding JSON.
	stops     = "\"'<>\\"
	urlEnd    = "/?#" + stops
	schemeSet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+-."
	hostSet   = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_."
)

// urlStart is one URL found in a word: where its text starts, where its authority starts (its path, for a
// relative URL), its form, and whether it starts inside the query of the URL before it, whose pairs it carries on.
type urlStart struct {
	from, auth                  int
	hostOnly, relative, inQuery bool
	ownerRelative               bool // the URL whose query it carries on, or itself, is relative
}

// urlParts calls f with the parts of each URL in v, in order: a scheme and ://, or at a token's start a // share,
// a host and :/ export, or a relative path. Each URL is read no further than the next one in its word, so the work
// is linear; one that starts inside a query carries that query on.
func urlParts(v string, f func(urlPart) error) error {
	var starts []urlStart
	pem := pemSpans(v)
	for w := 0; w < len(v); {
		if strings.IndexByte(blanks, v[w]) >= 0 {
			w++
			continue
		}
		end := until(v, w, len(v), blanks, false)
		starts = urlStarts(v, w, end, within(pem, w, w), starts[:0])
		open, owner := false, false
		for k, st := range starts {
			limit := end
			if k+1 < len(starts) {
				limit = starts[k+1].from
			}
			if st.inQuery = open; !open {
				owner = st.relative
			}
			st.ownerRelative = owner
			var err error
			if open, err = urlAt(v, st, limit, f); err != nil {
				return err
			}
		}
		w = end
	}
	return nil
}

// pemSpans are the PEM blocks of v, each from its BEGIN line to its END line.
func pemSpans(v string) [][2]int {
	var out [][2]int
	for at := 0; ; {
		b := strings.Index(v[at:], "-----BEGIN ")
		if b < 0 {
			return out
		}
		b += at
		e := strings.Index(v[b:], "-----END ")
		if e < 0 {
			return append(out, [2]int{b, len(v)})
		}
		out = append(out, [2]int{b, b + e})
		at = b + e + 1
	}
}

// urlStarts are the URLs that start in the word v[w:end]; inPEM says the word is a PEM block's.
func urlStarts(v string, w, end int, inPEM bool, out []urlStart) []urlStart {
	// A path that starts where a query or fragment is open is a value of it, not a URL of its own.
	open := false
	for k := w; k < end; k++ {
		switch {
		case strings.IndexByte(stops, v[k]) >= 0:
			open = false
			continue
		case len(out) > 0 && (v[k] == '?' || v[k] == '#'):
			open = true
			continue
		}
		switch {
		case strings.HasPrefix(v[k:end], "://"):
			if k > w && isLetter(v[k-1]) {
				from := k
				for from > w && strings.IndexByte(schemeSet, v[from-1]) >= 0 {
					from--
				}
				if n := len(out); n > 0 && from < out[n-1].auth {
					from = out[n-1].auth
				}
				out = append(out, urlStart{from: from, auth: k + 3})
			}
			k += 2
		case k > w && strings.IndexByte(tokenStart, v[k-1]) < 0:
		// A line of a certificate's base64 may start with two slashes.
		case k == w && inPEM && strings.HasPrefix(v[k:end], "//"):
			k++
		case strings.HasPrefix(v[k:end], "//"):
			out = append(out, urlStart{from: k, auth: k + 2})
			k++
		case v[k] == '/':
			if !open {
				out = append(out, urlStart{from: k, auth: k, relative: true})
			}
		default:
			h := k
			for h < end && strings.IndexByte(hostSet, v[h]) >= 0 {
				h++
			}
			if h > k && strings.HasPrefix(v[h:end], ":/") && !strings.HasPrefix(v[h:end], "://") &&
				strings.IndexByte(v[k:h], '.') >= 0 {
				out = append(out, urlStart{from: k, auth: k, hostOnly: true})
			}
			if h > k {
				k = h - 1
			}
		}
	}
	return out
}

// userEnd is where the userinfo of an authority cut at end ends when its password holds a byte that ends an
// authority: the authority holds a name, a colon and no port, and the last @ before limit follows; -1 if not.
func userEnd(v string, auth, end, limit int) int {
	c := strings.IndexByte(v[auth:end], ':')
	if c <= 0 || v[auth] == '[' || end < limit && strings.IndexByte(stops, v[end]) >= 0 {
		return -1
	}
	if port := v[auth+c+1 : end]; port != "" && strings.Trim(port, "0123456789") == "" {
		return -1
	}
	if at := strings.LastIndexByte(v[end:limit], '@'); at >= 0 {
		return end + at
	}
	return -1
}

// until is where the first byte of ends, or an & if amp, stands in v[i:limit], or limit.
func until(v string, i, limit int, ends string, amp bool) int {
	for i < limit && strings.IndexByte(ends, v[i]) < 0 && (!amp || v[i] != '&') {
		i++
	}
	return i
}

// urlAt calls f with the parts of the URL st starts, read no further than limit, and says whether its query was
// still open there, so the URL that starts at limit carries it on.
func urlAt(v string, st urlStart, limit int, f func(urlPart) error) (bool, error) {
	at := st.auth
	if !st.relative {
		end := until(v, st.auth, limit, urlEnd, st.inQuery)
		if st.hostOnly {
			end = st.auth + strings.Index(v[st.auth:limit], ":/")
		}
		host := st.auth
		u := strings.LastIndexByte(v[st.auth:end], '@') + st.auth
		if u < st.auth && !st.hostOnly {
			if u = userEnd(v, st.auth, end, limit); u >= 0 {
				end = until(v, u, limit, urlEnd, false)
			}
		}
		if u >= st.auth {
			pass := st.auth + strings.IndexByte(v[st.auth:u], ':')
			if pass < st.auth {
				pass = u
			}
			for _, p := range []urlPart{{st.auth, pass, partUser}, {pass + 1, u, partPassword}} {
				if p.end > p.at {
					if err := f(p); err != nil {
						return false, err
					}
				}
			}
			host = u + 1
		}
		h := v[host:end]
		if !strings.HasPrefix(h, "[") {
			if i := strings.IndexAny(h, hostEnd); i >= 0 {
				h = h[:i]
			}
			h = strings.TrimRight(h, ".:")
		}
		if h = hostPort(h); h != "" {
			if err := f(urlPart{host, host + len(h), partHost}); err != nil {
				return false, err
			}
		}
		if at = end; st.hostOnly {
			at = end + 1
		}
	}
	// The path, and the parameters of its segments.
	i := until(v, at, limit, ";?#"+stops, st.inQuery)
	for i < limit && v[i] == ';' {
		j := until(v, i+1, limit, urlEnd, st.inQuery)
		if err := pairs(v, i+1, j, false, false, f); err != nil {
			return false, err
		}
		i = until(v, j, limit, ";?#"+stops, st.inQuery)
	}
	open := false
	if i < limit && (v[i] == '?' || v[i] == '&') {
		j := until(v, i+1, limit, "#"+stops, false)
		if err := pairs(v, i+1, j, v[i] == '?', v[i] == '?' && st.relative || v[i] == '&' && st.ownerRelative, f); err != nil {
			return false, err
		}
		open, i = j == limit, j
	}
	if i < limit && v[i] == '#' {
		j := until(v, i+1, limit, stops, false)
		if err := pairs(v, i+1, j, false, false, f); err != nil {
			return false, err
		}
		open = j == limit
	}
	return open, nil
}

// replayed are the query options of the service a relative URL keeps, which replay needs: OData's, named with a
// $, and the service's own that have no $.
var replayed = map[string]bool{"only": true, "excerpt": true, "includeoriginofconditions": true}

// pairs calls f with each value of the name=value pairs in v[from:to], split at & and ;. A query that holds no =
// at all is one value, if keyless. A relative URL keeps the options replay needs.
func pairs(v string, from, to int, keyless, relative bool, f func(urlPart) error) error {
	if from >= to {
		return nil
	}
	if keyless && strings.IndexByte(v[from:to], '=') < 0 {
		if relative && (strings.HasPrefix(v[from:to], "$") || replayed[strings.ToLower(v[from:to])]) {
			return nil
		}
		return f(urlPart{from, to, partQuery})
	}
	for at := from; at < to; {
		next := until(v, at, to, "&;", false)
		if eq := strings.IndexByte(v[at:next], '='); eq >= 0 && at+eq+1 < next {
			if name := v[at : at+eq]; !relative || !strings.HasPrefix(name, "$") && !replayed[strings.ToLower(name)] {
				if err := f(urlPart{at + eq + 1, next, partQuery}); err != nil {
					return err
				}
			}
		}
		at = next + 1
	}
	return nil
}

// asRead is a classed original as the sweep reads its value: its URLs' credentials and query values redacted in
// place first, so the sweep replaces the whole value. A certificate and a number hold no URL.
func asRead(o identity.Original) identity.Original {
	if o.Class != identity.Cert && !o.Number {
		o.Value = inPlace(o.Value)
	}
	return o
}

// inPlace is t with its URLs' credentials and query values redacted, as the sweep first redacts them.
func inPlace(t string) string {
	out, _, _, _ := (&sweeper{}).inURLs(t)
	return out
}

// partValue is the value a URL part's text stands for: unescaped, and a query's + a space.
func partValue(text string, kind int) string {
	if kind == partQuery {
		text = strings.ReplaceAll(text, "+", " ")
	}
	return decoded(text)
}

// strong says whether a value read from a URL is swept beyond its URL too: eight characters or more, a letter and
// a digit, no number and no word of the vocabulary.
func strong(v string, vocab *rules.Vocabulary) bool {
	return mixed(v) && !number.MatchString(v) && !vocab.HasFold(v)
}

// mixed says whether v is of eight characters or more, a letter and a digit among them.
func mixed(v string) bool {
	return utf8.RuneCountInString(v) >= 8 && strings.ContainsAny(v, "0123456789") && strings.ContainsFunc(v, unicode.IsLetter)
}

// looksSecret says whether a value could be taken for a secret wherever it stands: eight characters or more, two or more
// of lower case, upper case, digits and signs among them, and neither a word of the vocabulary nor plain words.
func looksSecret(v string, vocab *rules.Vocabulary) bool {
	var lower, upper, digit, sign int
	for _, r := range v {
		switch {
		case unicode.IsDigit(r):
			digit = 1
		case unicode.IsUpper(r):
			upper = 1
		case unicode.IsLetter(r):
			lower = 1
		default:
			sign = 1
		}
	}
	return utf8.RuneCountInString(v) >= 8 && lower+upper+digit+sign >= 2 && !vocab.HasFold(v) &&
		slices.ContainsFunc(strings.Fields(v), func(w string) bool { return !plainWord(w) })
}

// plainWord says whether w is of letters alone, none but the first a capital unless all are.
func plainWord(w string) bool {
	_, first := utf8.DecodeRuneInString(w)
	return !strings.ContainsFunc(w, func(r rune) bool { return !unicode.IsLetter(r) }) &&
		(w[first:] == strings.ToLower(w[first:]) || w == strings.ToUpper(w))
}

// minDigits is the fewest digits a credential value of digits alone holds to be swept wherever it appears.
const minDigits = 16

// echoed says whether a credential value is swept wherever it appears, not only redacted where it stands: a strong
// one, or one of digits alone, at least minDigits of them.
func echoed(v string, vocab *rules.Vocabulary) bool {
	return strong(v, vocab) || longDigits(v)
}

// longDigits says whether v is of digits alone, at least minDigits of them.
func longDigits(v string) bool { return len(v) >= minDigits && strings.Trim(v, "0123456789") == "" }

// embeddedJSON is the document a string holds, if it is one: an object or an array, any white space before it.
func embeddedJSON(v string) ([]byte, bool) {
	if !startsJSON(v) {
		return nil, false
	}
	b := []byte(v)
	if n := depthOf(b); n >= 0 && n <= maxNesting {
		return b, true
	}
	return nil, false
}

// maxNesting is how deep an embedded document's brackets nest and it is still read.
const maxNesting = 3

var jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?`)

// startsJSON says whether a string starts as JSON: a bracket, then the start of a value or the closing bracket.
// An object's value starts with a name. A bracket that one number or literal closes, or that closes at once, is
// JSON only with nothing after it, so a bracketed number or date that starts a line of text is no JSON.
func startsJSON(v string) bool {
	t := strings.TrimLeft(v, blanks)
	if t == "" || t[0] != '{' && t[0] != '[' {
		return false
	}
	open := t[0]
	t = strings.TrimLeft(t[1:], blanks)
	if t == "" {
		return false
	}
	alone := func(rest string) bool {
		rest = strings.TrimLeft(rest, blanks)
		switch {
		case rest == "" || open == '[' && rest[0] == ',':
			return true
		case open == '[' && rest[0] == ']' || open == '{' && rest[0] == '}':
			return strings.TrimLeft(rest[1:], blanks) == ""
		}
		return false
	}
	switch {
	case t[0] == '"' || open == '[' && (t[0] == '{' || t[0] == '['):
		return true
	case t[0] == ']' || t[0] == '}':
		return alone(t)
	case open == '{':
		return false
	}
	if n := jsonNumber.FindString(t); n != "" {
		return alone(t[len(n):])
	}
	for _, w := range []string{"true", "false", "null"} {
		if rest, ok := strings.CutPrefix(t, w); ok {
			return alone(rest)
		}
	}
	return false
}

// maxEmbedded is how many documents deep the strings of a body are read as JSON.
const maxEmbedded = 2
