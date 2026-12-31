// SPDX-License-Identifier: BSD-3-Clause

// Package replica serves one capture under several identities: each replica swaps the capture's serials, UUIDs, MACs,
// addresses and names for values of its own, in the bodies and the headers of its answers. The path of a resource and the Id
// that ends it are served as captured even where they hold such a value: links, pins, placements and scenarios name them.
package replica

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json/jsontext"
	"errors"
	"iter"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/hwid"
	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/sanitize/classed"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/internal/framing"
	"github.com/sineferro/tyto/machine"
)

// maxTexts bounds the scalars of a body whose places are looked for, as a controller that writes into one does.
const maxTexts = 1 << 20

// redraws bounds the keys one replica tries before its identity is refused as colliding with another's.
const redraws = 8

// errIdentities is a capture whose identities cannot all be told apart for so many replicas.
var errIdentities = errors.New("replica: the replicas' identities cannot all be told apart")

// replicatedClasses says whether a replica serves its own values of each class. The others are no node's identity (an
// account, a timestamp) or are already redacted. A test holds it to identity.Classes.
var replicatedClasses = map[identity.Class]bool{
	identity.Serial: true, identity.UUID: true, identity.MAC: true, identity.IP: true, identity.Name: true,
	identity.Account: false, identity.Cert: false, identity.Freetext: false, identity.Timestamp: false,
	identity.Session: false, identity.Secret: false,
}

// replicated is the answer for a class, which must be listed: a class no one decided on is no silent "no".
func replicated(c identity.Class) bool {
	on, ok := replicatedClasses[c]
	if !ok {
		panic("replica: a class a replica has no rule for")
	}
	return on
}

// short is the length under which an identity value is swapped only where it is a whole string, or in a member
// that classes it: a short value standing apart in text is more often a word, or an enumeration's.
const short = 8

// found are the identity values of a capture, each once in each of its spellings that a draw tells apart, in the
// order first met, the members that held them classed, and every address its text holds, by held form: what a
// node serves as written where no draw swaps it, which no draw may then serve for another value.
type found struct {
	values  []identity.Original
	members map[string]bool
	present map[[2]string]bool
}

// replica is one node's identity: what it serves in place of each identity value of the capture.
type replica struct {
	swaps   map[string]string // by the text it replaces, in lower case
	numbers map[string]string // by the number a member holds as one, each a number too
	lengths []int             // of the texts swapped, longest first
	members map[string]bool   // where a short value is swapped wherever it stands
	exact   map[string]bool   // of the texts replaced, those whose own is written in its own case
	shown   []string          // what it serves for each value found
	parts   map[statekey.Key]string
}

// identities are the identity values the capture's answers hold: those the classed members of its bodies hold, and the MACs
// and the hosts of URLs that its other text and its headers hold.
func identities(s recorded.Store) found {
	f := found{members: map[string]bool{}, present: map[[2]string]bool{}}
	type spelling struct {
		class  identity.Class
		text   string
		number bool
	}
	seen := map[spelling]bool{}
	add := func(o identity.Original) {
		if o.Class == identity.Serial {
			o.Value = strings.Trim(o.Value, " ") // which some places pad to a width, and which is one serial there
		}
		// A serial of digits alone is one serial as a string and as a number, so it is drawn as a number is in both.
		o.Number = o.Number || o.Class == identity.Serial && integer(o.Value)
		k := spelling{o.Class, o.Class.Spelling(o.Value), o.Number}
		if !seen[k] {
			seen[k] = true
			f.values = append(f.values, o)
		}
	}
	text := func(member, v string) {
		for _, m := range macs(member, v) {
			add(identity.Original{Class: identity.MAC, Value: m})
		}
		if i, j, ok := urlHost(v); ok {
			add(identity.Original{Class: identity.IP, Value: v[i:j]})
		}
		for _, w := range strings.FieldsFunc(v, notAddress) {
			if _, _, _, ok := identity.ParseAddr(w); ok {
				f.present[identity.IP.Held(w)] = true
			}
		}
	}
	for _, r := range rewritten(s) {
		classed.Identities(r.Body, func(o identity.Original, names []string) {
			if !replicated(o.Class) {
				return
			}
			add(identity.Original{Class: o.Class, Value: o.Value, Prefix: o.Prefix, Domain: o.Domain, Number: o.Number,
				Shaped: o.Shaped, Image: o.Image})
			if len(names) > 0 {
				f.members[names[len(names)-1]] = true
			}
		})
		ts, ok := texts(r.Body)
		if !ok {
			ts = []span{{end: len(r.Body)}}
		}
		for _, t := range ts {
			if !t.number {
				dec, _ := decoded(r.Body[t.start:t.end], ok)
				text(t.member, dec)
			}
		}
		for _, h := range r.Headers {
			for _, t := range headerTexts(h) {
				text(t.member, h.Value[t.start:t.end])
			}
		}
	}
	return f
}

// Place is where a capture shows a number that identifies hardware: the digits of a MAC address or a UUID, in whatever notation
// and whatever is around it, or a serial number that is all of the text.
type Place struct {
	Path, Pointer string
	Class         identity.Class
	Number        string
}

// Places are the places of the numbers that identities finds, in the bodies of the resources that s holds, but for a link, an Id
// or a tag, which a replica does not rewrite, or a number that JSON writes as one. A text that may be numbers of several classes,
// as a serial number that has the digits of a MAC address, is one of each.
func Places(s recorded.Store) []Place {
	known := map[[2]string]bool{}
	for _, v := range identities(s).values {
		switch v.Class {
		case identity.Serial:
			known[[2]string{string(v.Class), v.Value}] = true
		case identity.UUID, identity.MAC:
			if digits := hwid.Read(v.Value); digits != "" {
				known[[2]string{string(v.Class), string(digits)}] = true
			}
		}
	}
	var out []Place
	for r := range s.Lent() {
		if r.Defect != "" || r.Status/100 != http.StatusOK/100 {
			continue
		}
		ts, _ := texts(r.Body)
		written := make(map[int]bool, len(ts))
		for _, t := range ts {
			written[t.start] = !t.number && !strings.Contains(t.member, "@odata.")
		}
		_ = jsondoc.VisitTrusted(r.Body, maxTexts, func(pointer []byte, kind byte, at jsondoc.Span) error {
			if kind != '"' || !written[at.Start+1] {
				return nil
			}
			text, _ := decoded(r.Body[at.Start+1:at.End-1], true)
			for _, n := range numbersIn(text) {
				if known[[2]string{string(n.Class), n.Number}] {
					n.Path, n.Pointer = r.Path, string(pointer)
					out = append(out, n)
				}
			}
			return nil
		})
	}
	return out
}

// numbersIn are the numbers that text may show, without their place.
func numbersIn(text string) []Place {
	out := []Place{{Class: identity.Serial, Number: strings.Trim(text, " ")}}
	hex := 0 // a search for a number is dear, and most texts of a capture have too few digits for one
	for i := range len(text) {
		if strings.IndexByte("0123456789abcdefABCDEF", text[i]) >= 0 {
			hex++
		}
	}
	if hex < hwid.MACDigits {
		return out
	}
	if mac := hwid.ReadIn(text, hwid.MACDigits); mac != "" {
		out = append(out, Place{Class: identity.MAC, Number: string(mac)})
	}
	if hex < hwid.UUIDDigits {
		return out
	}
	if uuid := hwid.ReadIn(text, hwid.UUIDDigits); uuid != "" {
		out = append(out, Place{Class: identity.UUID, Number: string(uuid)})
	}
	return out
}

// integer says whether v is a whole number as JSON writes one, with no sign.
func integer(v string) bool {
	return v != "" && strings.Trim(v, "0123456789") == "" && (v[0] != '0' || v == "0")
}

// urlHost is where an address stands as the host of a URL-valued string v: after a scheme's "//", or at the start of
// an address followed by a path, past any user information, before any port, in brackets if IPv6.
func urlHost(v string) (start, end int, ok bool) {
	if k := strings.Index(v, "://"); k > 0 && isScheme(v[:k]) {
		start = k + 3
	}
	auth := v[start:]
	if k := strings.IndexAny(auth, "/?#"); k >= 0 {
		auth = auth[:k]
	} else if start == 0 {
		return 0, 0, false // an address alone, with no path, is no URL
	}
	if k := strings.LastIndexByte(auth, '@'); k >= 0 {
		start, auth = start+k+1, auth[k+1:]
	}
	host := auth
	if strings.HasPrefix(auth, "[") {
		k := strings.IndexByte(auth, ']')
		if k < 0 || k+1 < len(auth) && auth[k+1] != ':' {
			return 0, 0, false
		}
		start, host = start+1, auth[1:k]
	} else if k := strings.IndexByte(auth, ':'); k >= 0 {
		host = auth[:k]
	}
	if a, suffix, _, ok := identity.ParseAddr(host); !ok || suffix != "" || strings.HasPrefix(auth, "[") != a.Is6() {
		return 0, 0, false
	}
	return start, start + len(host), true
}

// isScheme says whether v is a URL scheme: a letter, then letters, digits, plus, hyphen and dot.
func isScheme(v string) bool {
	for i := range len(v) {
		c := v[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if !letter && (i == 0 || !strings.ContainsRune("0123456789+-.", rune(c))) {
			return false
		}
	}
	return v != ""
}

func notAddress(r rune) bool { return !strings.ContainsRune(".:0123456789abcdefABCDEF", r) }

// rewritten are the answers of the capture that a replica rewrites: every one but a declared defect.
func rewritten(s recorded.Store) []importer.Resource {
	var out []importer.Resource
	for _, list := range [][]importer.Resource{s.Resources(), s.Failures(), s.Queries()} {
		for _, r := range list {
			if r.Defect == "" {
				out = append(out, r)
			}
		}
	}
	for _, p := range s.Probes() {
		if p.Answer != nil && p.Answer.Defect == "" {
			out = append(out, *p.Answer)
		}
	}
	return out
}

// Nodes are the nodes of one run that serve a capture, numbered from First on.
type Nodes struct {
	Deployment   string
	Drawn        bool // each has an identity of its own; else it is the capture's, but for what is stated
	First, Count int
	Parts        machine.Parts                   // of the machine that the capture shows; none for a replay
	Stated       map[int]map[statekey.Key]string // of each node's parts, by its number; Parts.Check took them
}

// View is what one node serves in place of the capture, and which numbers of its parts were worked out by their keys.
type View struct {
	Store   recorded.Store
	Numbers map[statekey.Key]string
}

// Draw is a view of s for each of the nodes d. What is drawn of a node depends on the deployment, its number and what is stated
// in the run alone, never on First or Count. An error where the nodes up to the last cannot be told apart.
func Draw(s recorded.Store, d Nodes) ([]View, error) {
	rs, err := replicas(identities(s), d)
	if err != nil {
		return nil, err
	}
	out := make([]View, d.Count)
	for i, r := range rs[d.First-1:] {
		out[i] = View{served{s, r}, r.parts}
	}
	return out, nil
}

// replicas draw the identities of the nodes of d, from the first of the deployment on: node i's under the HMAC keyed by the
// deployment id over i, no value drawn that an earlier node holds or that is stated of any, drawn again under the next key should
// one slip through. So node i's identity depends on the deployment id, i and what is stated alone, never on the last. What is
// worked out by the keys of its parts then takes the place of what was drawn.
func replicas(f found, d Nodes) ([]*replica, error) {
	last := d.First + d.Count - 1
	if d.Drawn && last*addressesV4(f) > identity.MaxIPv4 {
		return nil, errIdentities
	}
	captured := make([]string, len(f.values))
	for k, v := range f.values {
		captured[k] = v.Value
	}
	taken, stated, addresses := map[[2]string]bool{}, map[[2]string]bool{}, map[hwid.Digits]bool{}
	for _, numbers := range d.Stated {
		for k, text := range numbers {
			if c, number := d.Parts.Number(k, text); number != "" {
				stated[c.Held(number)], addresses[machine.AddressOf(hwid.Read(number))] = true, true
			}
		}
	}
	o := identity.Options{WholeMAC: true, KeepDistances: true, Taken: func(c identity.Class, p string) bool {
		return taken[c.Held(p)] || stated[c.Held(p)] || f.present[c.Held(p)]
	}}
	out := make([]*replica, 0, last)
	for i := 1; i <= last; i++ {
		drew := captured
		if d.Drawn {
			var err error
			if drew, err = drawnApart(f, d.Deployment, i, taken, o); err != nil {
				return nil, err
			}
		}
		mine := map[hwid.Digits]bool{}
		for _, p := range drew {
			mine[machine.AddressOf(hwid.Read(p))] = true
		}
		numbers := d.Parts.Numbers(d.Stated[i], d.Drawn, replicaKey(d.Deployment, i, 0), func(address hwid.Digits) bool {
			return addresses[address] || mine[address]
		})
		r := swapped(f, drew, d.Parts.Renames(numbers))
		r.parts = numbers
		for k, p := range r.shown {
			taken[f.values[k].Class.Held(p)], addresses[machine.AddressOf(hwid.Read(p))] = true, true
		}
		for k, text := range numbers {
			_, number := d.Parts.Number(k, text)
			addresses[machine.AddressOf(hwid.Read(number))] = true
		}
		out = append(out, r)
	}
	return out, nil
}

// addressesV4 is how many IPv4 addresses of f each node draws its own of.
func addressesV4(f found) int {
	v4 := map[string]bool{}
	for _, v := range f.values {
		if a, _, _, ok := identity.ParseAddr(v.Value); ok && v.Class == identity.IP && a.Is4() && !identity.Kept(a) &&
			!pinned(v) {
			v4[a.String()] = true
		}
	}
	return len(v4)
}

// drawnApart are the values drawn of node i for those of f, none of them taken.
func drawnApart(f found, deployment string, i int, taken map[[2]string]bool, o identity.Options) ([]string, error) {
	for try := range redraws {
		drew, err := draw(replicaKey(deployment, i, try), f.values, o)
		if err != nil {
			continue
		}
		clash := false
		for k, p := range drew {
			clash = clash || taken[f.values[k].Class.Held(p)] && !pinned(f.values[k])
		}
		if !clash {
			return drew, nil
		}
	}
	return nil, errIdentities
}

// pinned says whether a value's pseudonym has no freedom to differ between nodes: an IPv4 network or broadcast
// address keeps its last octet in one of the two reserved networks.
func pinned(v identity.Original) bool {
	a, _, _, ok := identity.ParseAddr(v.Value)
	return v.Class == identity.IP && ok && a.Is4() && (a.As4()[3] == 0 || a.As4()[3] == 255)
}

// replicaKey is the key node i of deployment draws under, on its try-th draw.
func replicaKey(deployment string, i, try int) []byte {
	h := hmac.New(sha256.New, []byte(deployment))
	h.Write(framing.Message("replica", strconv.Itoa(i), strconv.Itoa(try)))
	return h.Sum(nil)
}

// swapped is the replica that serves drew[k] for f.values[k] as written, or what renamed gives for that value, and in each other
// notation its class is written in: a MAC's or UUID's, and an address bare, which an IPv4-mapped one holds.
func swapped(f found, drew []string, renamed func(string) (to string, exact, ok bool)) *replica {
	r := &replica{swaps: map[string]string{}, numbers: map[string]string{}, members: f.members, exact: map[string]bool{},
		shown: slices.Clone(drew)}
	for k, v := range f.values {
		if to, exact, ok := renamed(v.Value); ok {
			r.shown[k], r.exact[strings.ToLower(v.Value)] = to, exact
		}
	}
	put := func(from, to string) {
		k := strings.ToLower(from)
		if _, ok := r.swaps[k]; !ok { // one that stays too, so that no shorter one is swapped within it
			r.swaps[k] = to
		}
	}
	for k, v := range f.values {
		p := r.shown[k]
		put(v.Value, p)
		if v.Number {
			r.numbers[v.Value] = p
			if !integer(p) {
				r.numbers[v.Value] = drew[k] // a JSON number can be no other text
			}
		}
		from, err1 := identity.Notations(v.Class, v.Value)
		to, err2 := identity.Notations(v.Class, p)
		if err1 == nil && err2 == nil && len(from) == len(to) {
			for j := range from {
				put(from[j], to[j])
			}
		}
		if v.Class == identity.IP {
			a, _, _, ok1 := identity.ParseAddr(v.Value)
			b, _, _, ok2 := identity.ParseAddr(p)
			if ok1 && ok2 {
				put(a.String(), b.String())
			}
		}
	}
	for t := range r.swaps {
		if !slices.Contains(r.lengths, len(t)) {
			r.lengths = append(r.lengths, len(t))
		}
	}
	slices.SortFunc(r.lengths, func(a, b int) int { return b - a })
	return r
}

// styled is to written as found is: in upper case if found's letters all are, in lower case if none is, else as
// drawn.
func styled(found, to string) string {
	upper, lower := strings.ContainsFunc(found, unicode.IsUpper), strings.ContainsFunc(found, unicode.IsLower)
	switch {
	case upper && !lower:
		return strings.ToUpper(to)
	case !upper:
		return strings.ToLower(to)
	}
	return to
}

func alnum(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func hexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// macs are the MACs a text holds standing apart from letters and digits: six pairs of hex digits joined by colons
// or by hyphens, and, where the text names a MAC or is a boot order's, twelve bare hex digits with a letter among
// them. A MAC of zeros or of ones names no device.
func macs(member, v string) []string {
	var out []string
	low := strings.ToLower(v)
	bare := strings.Contains(low, "mac") || strings.HasSuffix(strings.ToLower(member), "bootorder")
	for i := 0; i+12 <= len(v); i++ {
		if !apart(v, i) {
			continue
		}
		if m, ok := paired(v[i:]); ok {
			out = append(out, m)
			i += len(m) - 1
			continue
		}
		run := v[i : i+12]
		if bare && strings.Trim(run, "0123456789abcdefABCDEF") == "" && strings.ContainsAny(run, "abcdefABCDEF") &&
			(i+12 == len(v) || !alnum(v[i+12]) && v[i+12] != '-' && v[i+12] != ':') {
			out = append(out, run)
			i += 11
		}
	}
	return slices.DeleteFunc(out, func(m string) bool {
		h := hwid.Hex(m)
		return strings.Trim(h, "0") == "" || strings.Trim(h, "f") == ""
	})
}

// apart says whether a MAC may start at v[i]: no letter or digit stands before it, nor a hyphen, as in a GUID, nor
// a pair of hex digits and its separator, as in a longer run of pairs.
func apart(v string, i int) bool {
	if i == 0 {
		return true
	}
	if alnum(v[i-1]) || v[i-1] == '-' {
		return false
	}
	return v[i-1] != ':' || i < 3 || !hexDigit(v[i-2]) || !hexDigit(v[i-3]) || i > 3 && alnum(v[i-4])
}

// paired is the MAC of six pairs that v starts with, if it starts with one that ends where no letter or digit, nor
// its separator, follows.
func paired(v string) (string, bool) {
	if len(v) < 17 || v[2] != ':' && v[2] != '-' {
		return "", false
	}
	sep := v[2]
	for k := range 17 {
		if k%3 == 2 && v[k] != sep || k%3 != 2 && !hexDigit(v[k]) {
			return "", false
		}
	}
	if len(v) > 17 && (alnum(v[17]) || v[17] == sep) {
		return "", false
	}
	return v[:17], true
}

// span is a value that a replica rewrites, as written: a string of a JSON body between its quotes, or a number of one, and
// the member it is the value of or an element of; or a part of a header's value, and the header's name.
type span struct {
	member     string
	start, end int
	number     bool
}

// texts are the strings and the numbers of a JSON body that a replica rewrites, in order. A member's name, an Id, a path and
// an OData annotation but the entity tag, which the ETag header repeats, are never rewritten, so every link still finds what
// it names. A body that is not one JSON value holds none, and is not one (ok false).
func texts(body []byte) (_ []span, ok bool) {
	d := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	var out []span
	var walk func(member string) error
	walk = func(member string) error {
		switch d.PeekKind() {
		case '{', '[':
			open, err := d.ReadToken()
			if err != nil {
				return err
			}
			end := jsontext.Kind('}')
			if open.Kind() == '[' {
				end = ']'
			}
			for d.PeekKind() != end {
				next := member
				if open.Kind() == '{' {
					name, err := d.ReadToken()
					if err != nil {
						return err
					}
					next = name.String()
				}
				if err := walk(next); err != nil {
					return err
				}
			}
			_, err = d.ReadToken()
			return err
		case '"', '0':
			raw, err := d.ReadValue()
			if err != nil {
				return err
			}
			end, number := int(d.InputOffset()), raw.Kind() == '0'
			start := end - len(raw)
			if !number {
				start, end = start+1, end-1
			}
			v := body[start:end]
			named := member == "Id" || strings.Contains(member, "@odata.") && !strings.HasSuffix(member, "@odata.etag")
			if !named && !bytes.HasPrefix(v, []byte("/")) && !bytes.HasPrefix(v, []byte(`\/`)) {
				out = append(out, span{member, start, end, number})
			}
			return nil
		}
		_, err := d.ReadValue()
		return err
	}
	if walk("") != nil {
		return nil, false
	}
	return out, true
}

// offsets are, for each byte of a string as decoded and one more for its end, where in its raw text it came from; nil
// where nothing was escaped, so every byte is where it was written.
type offsets []int

func (o offsets) at(i int) int {
	if o == nil {
		return i
	}
	return o[i]
}

// decoded is a JSON string's text as written between its quotes, escapes decoded when escaped, and its offsets in raw.
func decoded(raw []byte, escaped bool) (string, offsets) {
	if !escaped || bytes.IndexByte(raw, '\\') < 0 {
		return string(raw), nil
	}
	off := make(offsets, 0, len(raw)+1)
	var b []byte
	for i := 0; i < len(raw); {
		at := i
		if raw[i] != '\\' || i+1 == len(raw) {
			b, off, i = append(b, raw[i]), append(off, at), i+1
			continue
		}
		var r rune
		switch c := raw[i+1]; c {
		case 'u':
			r, i = escapedRune(raw, i)
		case 'b', 'f', 'n', 'r', 't':
			r, i = rune(map[byte]byte{'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t'}[c]), i+2
		default:
			r, i = rune(c), i+2
		}
		n := len(b)
		b = utf8.AppendRune(b, r)
		for range len(b) - n {
			off = append(off, at)
		}
	}
	return string(b), append(off, len(raw))
}

// escapedRune is the rune a \uXXXX escape at raw[i] writes, a surrogate pair's two escapes joined, and the offset
// past it; an escape that writes no rune is U+FFFD.
func escapedRune(raw []byte, i int) (rune, int) {
	hex4 := func(j int) (rune, bool) {
		if j+6 > len(raw) || raw[j] != '\\' || raw[j+1] != 'u' {
			return 0, false
		}
		n, err := strconv.ParseUint(string(raw[j+2:j+6]), 16, 16)
		return rune(n), err == nil
	}
	r, ok := hex4(i)
	if !ok {
		return utf8.RuneError, i + 2
	}
	if utf16.IsSurrogate(r) {
		if lo, ok := hex4(i + 6); ok {
			if j := utf16.DecodeRune(r, lo); j != utf8.RuneError {
				return j, i + 12
			}
		}
		return utf8.RuneError, i + 6
	}
	return r, i + 6
}

// sweep is body as the replica serves it: rewritten in each string and number it holds, or in a body that is not JSON as one
// text. A body it changes nothing in is body itself.
func (r *replica) sweep(body []byte) []byte {
	if len(r.swaps) == 0 {
		return body
	}
	ts, ok := texts(body)
	if !ok {
		ts = []span{{end: len(body)}}
	}
	return r.rewrite(body, ts, ok)
}

// vocabulary are the headers whose value is a count, a date or a word of HTTP's own, which is no identity however it reads.
var vocabulary = map[string]bool{"age": true, "allow": true, "cache-control": true, "connection": true,
	"content-encoding": true, "content-length": true, "content-type": true, "date": true, "expires": true,
	"keep-alive": true, "last-modified": true, "odata-version": true, "retry-after": true, "transfer-encoding": true,
	"vary": true}

// located is a path in a header's value, with the scheme and authority of its URL before it, if any.
var located = regexp.MustCompile(`(?:^|[\s<"'=,;])` +
	`(?:([A-Za-z][A-Za-z0-9+.-]*://[^/?#\s<>"']*)(?:[/?#][^\s<>"']*)?|(/[^\s<>"']*))`)

// headerTexts are the parts of h's value that a replica rewrites, in order: all of it but its paths, which find resources as
// a body's links do. The scheme and authority of a URL are a part of their own.
func headerTexts(h importer.Header) []span {
	if vocabulary[strings.ToLower(h.Name)] {
		return nil
	}
	var out []span
	add := func(start, end int) {
		if start < end {
			out = append(out, span{member: h.Name, start: start, end: end})
		}
	}
	at := 0
	for _, m := range located.FindAllStringSubmatchIndex(h.Value, -1) {
		if url := m[2]; url >= 0 {
			add(at, url)
			add(url, m[3])
		} else {
			add(at, m[4])
		}
		at = m[1]
	}
	add(at, len(h.Value))
	return out
}

// head is hs as the replica serves them; hs itself where it changes none.
func (r *replica) head(hs []importer.Header) []importer.Header {
	out := hs
	for i, h := range hs {
		if v := string(r.rewrite([]byte(h.Value), headerTexts(h), false)); v != h.Value {
			if &out[i] == &hs[i] {
				out = slices.Clone(hs) // a store may have lent hs
			}
			out[i].Value = v
		}
	}
	return out
}

// rewrite is raw with what the replica swaps replaced in the spans ts, whose escapes are read as what they write where
// escaped. In a string each text it swaps standing apart from letters and digits is replaced in its own case, the longest
// first; a short one only where it is the whole string, a URL's host, or its member classes it. A number is replaced whole,
// a short one only where its member classes it: elsewhere it may count something.
func (r *replica) rewrite(raw []byte, ts []span, escaped bool) []byte {
	var out []byte
	at := 0 // the bytes of raw before this are in out
	for _, t := range ts {
		written := raw[t.start:t.end]
		if t.number {
			if to, ok := r.numbers[string(written)]; ok && (len(written) >= short || r.members[t.member]) {
				out, at = append(append(out, raw[at:t.start]...), to...), t.end
			}
			continue
		}
		dec, off := decoded(written, escaped)
		hostAt, hostEnd, isURL := urlHost(dec)
		for i := 0; i < len(dec); i++ {
			if i > 0 && alnum(dec[i-1]) {
				continue
			}
			for _, n := range r.lengths {
				if i+n > len(dec) || i+n < len(dec) && alnum(dec[i+n]) {
					continue
				}
				found := dec[i : i+n]
				to, hit := r.swaps[strings.ToLower(found)]
				atHost := isURL && i == hostAt && i+n == hostEnd
				if !hit || n < short && n != len(dec) && !r.members[t.member] && !atHost {
					continue
				}
				out = append(out, raw[at:t.start+off.at(i)]...)
				if key := strings.ToLower(found); !r.exact[key] {
					if to = styled(found, to); key == strings.ToLower(to) {
						to = found
					}
				}
				out = append(out, inPlace(to, found, written, off, i, escaped)...)
				at = t.start + off.at(i+n)
				i += n - 1
				break
			}
		}
	}
	if out == nil {
		return raw
	}
	return append(out, raw[at:]...)
}

// inPlace is to as it is written in place of found, which stands at i of the text decoded from raw at off: each
// character to keeps of found, where to keeps found's length, written as found writes it, escapes and all; else escaped as a
// JSON string has to have it where escaped, and a slash if found escapes one.
func inPlace(to, found string, raw []byte, off offsets, i int, escaped bool) []byte {
	slashed := bytes.Contains(raw[off.at(i):off.at(i+len(found))], []byte(`\/`))
	var out []byte
	for j, n := 0, 0; j < len(to); j += n {
		_, n = utf8.DecodeRuneInString(to[j:])
		switch {
		case len(to) == len(found) && to[j:j+n] == found[j:j+n]:
			out = append(out, raw[off.at(i+j):off.at(i+j+n)]...)
			continue
		case escaped && (to[j] == '"' || to[j] == '\\') || slashed && to[j] == '/':
			out = append(out, '\\')
		}
		out = append(out, to[j:j+n]...)
	}
	return out
}

type served struct {
	recorded.Store
	r *replica
}

// answer is x as the replica serves it: a declared defect as captured.
func (r *replica) answer(x importer.Resource) importer.Resource {
	if x.Defect == "" {
		x.Body, x.Headers = r.sweep(x.Body), r.head(x.Headers)
	}
	return x
}

func (s served) swept(rs []importer.Resource) []importer.Resource {
	for i := range rs {
		rs[i] = s.r.answer(rs[i])
	}
	return rs
}

func (s served) one(r importer.Resource, ok bool) (importer.Resource, bool) { return s.r.answer(r), ok }

func (s served) Resources() []importer.Resource { return s.swept(s.Store.Resources()) }

func (s served) Lent() iter.Seq[importer.Resource] {
	return func(yield func(importer.Resource) bool) {
		for r := range s.Store.Lent() {
			if !yield(s.r.answer(r)) {
				return
			}
		}
	}
}

func (s served) Resource(path string) (importer.Resource, bool) {
	return s.one(s.Store.Resource(path))
}

func (s served) Failures() []importer.Resource { return s.swept(s.Store.Failures()) }

func (s served) Failure(path string) (importer.Resource, bool) {
	return s.one(s.Store.Failure(path))
}

func (s served) Query(path, query string) (importer.Resource, bool) {
	return s.one(s.Store.Query(path, query))
}

func (s served) Queries() []importer.Resource { return s.swept(s.Store.Queries()) }

// Probes are the capture's, each with the tag it sent as the replica tags what it asked for.
func (s served) Probes() []importer.Probe {
	ps := s.Store.Probes()
	for i, p := range ps {
		ps[i].Tag = s.r.head([]importer.Header{{Name: "If-None-Match", Value: p.Tag}})[0].Value
		if p.Answer != nil {
			*p.Answer = s.r.answer(*p.Answer)
		}
	}
	return ps
}
