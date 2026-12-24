// SPDX-License-Identifier: BSD-3-Clause

// Package replica serves one capture under several identities: each replica swaps the capture's serials, UUIDs, MACs,
// addresses and names for values of its own.
package replica

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json/jsontext"
	"errors"
	"iter"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/sanitize/classed"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/internal/framing"
)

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
	lengths []int             // of the texts swapped, longest first
	members map[string]bool   // where a short value is swapped wherever it stands
}

// identities are the identity values the capture's bodies hold: those its classed members hold, and the MACs its
// other text holds.
func identities(s recorded.Store) found {
	f := found{members: map[string]bool{}, present: map[[2]string]bool{}}
	seen := map[[2]string]bool{}
	add := func(o identity.Original) {
		k := [2]string{string(o.Class), o.Class.Spelling(o.Value)}
		if !seen[k] {
			seen[k] = true
			f.values = append(f.values, o)
		}
	}
	for _, body := range bodies(s) {
		classed.Identities(body, func(o identity.Original, names []string) {
			if o.Number || !replicated(o.Class) {
				return
			}
			add(identity.Original{Class: o.Class, Value: o.Value, Prefix: o.Prefix, Domain: o.Domain, Shaped: o.Shaped,
				Image: o.Image})
			if len(names) > 0 {
				f.members[names[len(names)-1]] = true
			}
		})
		ts, ok := texts(body)
		if !ok {
			ts = []text{{start: 0, end: len(body)}}
		}
		for _, t := range ts {
			dec, _ := decoded(body[t.start:t.end], ok)
			for _, m := range macs(t.member, dec) {
				add(identity.Original{Class: identity.MAC, Value: m})
			}
			if i, j, ok := urlHost(dec); ok {
				add(identity.Original{Class: identity.IP, Value: dec[i:j]})
			}
			for _, w := range strings.FieldsFunc(dec, notAddress) {
				if _, _, _, ok := identity.ParseAddr(w); ok {
					f.present[identity.IP.Held(w)] = true
				}
			}
		}
	}
	return f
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

func bodies(s recorded.Store) [][]byte {
	var out [][]byte
	for _, list := range [][]importer.Resource{s.Resources(), s.Failures(), s.Queries()} {
		for _, r := range list {
			if r.Defect == "" {
				out = append(out, r.Body)
			}
		}
	}
	for _, p := range s.Probes() {
		if p.Answer != nil && p.Answer.Defect == "" {
			out = append(out, p.Answer.Body)
		}
	}
	return out
}

// Draw is n views of s, each serving the identity of a node of deployment in place of the capture's own, from the node
// numbered first on: a node's identity depends on the deployment and its number alone, never on first or n. An error where
// the nodes up to the last cannot be told apart.
func Draw(s recorded.Store, deployment string, first, n int) ([]recorded.Store, error) {
	rs, err := replicas(identities(s), deployment, first+n-1)
	if err != nil {
		return nil, err
	}
	out := make([]recorded.Store, n)
	for i, r := range rs[first-1:] {
		out[i] = served{s, r}
	}
	return out, nil
}

// replicas draw the identities of nodes 1 to n of deployment: node i's under the HMAC keyed by the deployment id
// over i, no value drawn that an earlier node holds, drawn again under the next key should one slip through. So
// node i's identity depends on the deployment id and i alone, never on n.
func replicas(f found, deployment string, n int) ([]*replica, error) {
	v4 := map[string]bool{}
	for _, v := range f.values {
		if a, _, _, ok := identity.ParseAddr(v.Value); ok && v.Class == identity.IP && a.Is4() && !identity.Kept(a) &&
			!pinned(v) {
			v4[a.String()] = true
		}
	}
	if n*len(v4) > identity.MaxIPv4 {
		return nil, errIdentities
	}
	taken := map[[2]string]bool{}
	o := identity.Options{WholeMAC: true, Taken: func(c identity.Class, p string) bool {
		return taken[c.Held(p)] || f.present[c.Held(p)]
	}}
	out := make([]*replica, 0, n)
	for i := 1; i <= n; i++ {
		var r *replica
		for try := 0; r == nil; try++ {
			if try == redraws {
				return nil, errIdentities
			}
			drew, err := draw(replicaKey(deployment, i, try), f.values, o)
			if err != nil {
				continue
			}
			clash := false
			for k, p := range drew {
				clash = clash || taken[f.values[k].Class.Held(p)] && !pinned(f.values[k])
			}
			if !clash {
				r = swapped(f, drew)
				for k, p := range drew {
					taken[f.values[k].Class.Held(p)] = true
				}
			}
		}
		out = append(out, r)
	}
	return out, nil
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

// swapped is the replica that serves drew[k] for f.values[k] as written, and in each other notation its class is
// written in: a MAC's or UUID's, and an address bare, which an IPv4-mapped one holds.
func swapped(f found, drew []string) *replica {
	r := &replica{swaps: map[string]string{}, members: f.members}
	put := func(from, to string) {
		k := strings.ToLower(from)
		if _, ok := r.swaps[k]; !ok && k != strings.ToLower(to) {
			r.swaps[k] = to
		}
	}
	for k, v := range f.values {
		put(v.Value, drew[k])
		from, err1 := identity.Notations(v.Class, v.Value)
		to, err2 := identity.Notations(v.Class, drew[k])
		if err1 == nil && err2 == nil && len(from) == len(to) {
			for j := range from {
				put(from[j], to[j])
			}
		}
		if v.Class == identity.IP {
			a, _, _, ok1 := identity.ParseAddr(v.Value)
			p, _, _, ok2 := identity.ParseAddr(drew[k])
			if ok1 && ok2 {
				put(a.String(), p.String())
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
		h := identity.Hex(m)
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

// text is a string value of a JSON body, as written between its quotes, and the member it is the value of or an
// element of.
type text struct {
	member     string
	start, end int
}

// texts are the string values of a JSON body that a replica rewrites, in order. A member's name, an Id, an OData
// annotation and a path are never rewritten, so every link still finds what it names. A body that is not one JSON
// value holds none, and is not one (ok false).
func texts(body []byte) (_ []text, ok bool) {
	d := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	var out []text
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
		case '"':
			raw, err := d.ReadValue()
			if err != nil {
				return err
			}
			v := raw[1 : len(raw)-1]
			if member != "Id" && !strings.Contains(member, "@odata.") && !bytes.HasPrefix(v, []byte("/")) &&
				!bytes.HasPrefix(v, []byte(`\/`)) {
				end := int(d.InputOffset()) - 1
				out = append(out, text{member, end - len(v), end})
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

// sweep is body as the replica serves it. In each string it rewrites, and in a body that is not JSON as one text,
// each text it swaps standing apart from letters and digits, escapes read as what they write, is replaced in its own
// case, the longest first; a short one only where it is the whole string, a URL's host, or its member classes it. A
// body it changes nothing in is body itself.
func (r *replica) sweep(body []byte) []byte {
	if len(r.swaps) == 0 {
		return body
	}
	ts, ok := texts(body)
	if !ok {
		ts = []text{{start: 0, end: len(body)}}
	}
	var out []byte
	at := 0 // the bytes of body before this are in out
	for _, t := range ts {
		raw := body[t.start:t.end]
		dec, off := decoded(raw, ok)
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
				out = append(out, body[at:t.start+off.at(i)]...)
				out = append(out, written(styled(found, to), found, raw, off, i)...)
				at = t.start + off.at(i+n)
				i += n - 1
				break
			}
		}
	}
	if out == nil {
		return body
	}
	return append(out, body[at:]...)
}

// written is to as it is written in place of found, which stands at i of the text decoded from raw at off: each
// character to keeps of found, where to keeps found's length, written as found writes it, escapes and all; else a
// slash escaped if found escapes one.
func written(to, found string, raw []byte, off offsets, i int) []byte {
	if len(to) != len(found) {
		if bytes.Contains(raw[off.at(i):off.at(i+len(found))], []byte(`\/`)) {
			to = strings.ReplaceAll(to, "/", `\/`)
		}
		return []byte(to)
	}
	var out []byte
	for j := range len(to) {
		if to[j] == found[j] {
			out = append(out, raw[off.at(i+j):off.at(i+j+1)]...)
		} else {
			out = append(out, to[j])
		}
	}
	return out
}

type served struct {
	recorded.Store
	r *replica
}

func (s served) swept(rs []importer.Resource) []importer.Resource {
	for i := range rs {
		if rs[i].Defect == "" {
			rs[i].Body = s.r.sweep(rs[i].Body)
		}
	}
	return rs
}

func (s served) one(r importer.Resource, ok bool) (importer.Resource, bool) {
	if r.Defect == "" {
		r.Body = s.r.sweep(r.Body)
	}
	return r, ok
}

func (s served) Resources() []importer.Resource { return s.swept(s.Store.Resources()) }

func (s served) Lent() iter.Seq[importer.Resource] {
	return func(yield func(importer.Resource) bool) {
		for r := range s.Store.Lent() {
			if r, _ = s.one(r, true); !yield(r) {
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

func (s served) Probes() []importer.Probe {
	ps := s.Store.Probes()
	for i := range ps {
		if ps[i].Answer != nil && ps[i].Answer.Defect == "" {
			ps[i].Answer.Body = s.r.sweep(ps[i].Answer.Body)
		}
	}
	return ps
}
