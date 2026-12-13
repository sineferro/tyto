// SPDX-License-Identifier: BSD-3-Clause

package rules

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/identity"
)

var errRefused = errors.New("rules: not a JSON body")

// MaxValue is the most bytes of a classified value taken in its class; a longer one is a secret.
const MaxValue = 64 << 10

// Rule is one property rule.
type Rule struct {
	Property string
	Type     string
	Action   Action
	// Class is the identity class a replace rule draws its values in; it is empty for any other action.
	Class  string
	Prefix string
	Domain bool
	Suffix bool
	Image  bool
	// Members makes a keep rule cover only a string directly under one of them, each name exact, in the resource's
	// own member of exactly the rule's name.
	Members []string
	// whole makes a review rule cover what its property holds, but a secret's: only a key store's subjects and
	// issuers, whose names are a public certificate's.
	whole bool
}

// File is one rule file.
type File struct {
	Name       string
	Version    int
	Properties []Rule
	parts      []part
	// Placeholders are values no rule collects.
	Placeholders []string
	// CredentialHeaders are headers a vendor uses for credentials, beyond those every run redacts.
	CredentialHeaders []string
	sum               string
}

func (r Rule) identifier() bool { return r.Action == ActionReplace }

// CredentialHeaders are the credential headers the set's files add.
func (s *Set) CredentialHeaders() []string {
	var out []string
	for _, f := range s.files {
		out = append(out, f.CredentialHeaders...)
	}
	return out
}

// part collects the names a pattern finds inside a string of one member of one type of resource.
type part struct {
	typ, member string
	re          *regexp.Regexp
}

// Parts are the names the set's parts find in v, the string value of member of a resource of type typ: each part
// of that type, and of that member without regard to case where it names one, collects the group of every match of
// its pattern. Each is a name drawn in its own shape. A group that matched nothing, or no byte, collects nothing.
// A scan is linear in the string, and the pattern's instructions (maxProg, at load) bound its cost per byte; how many
// names a run collects is the collector's to cap.
func (s *Set) Parts(typ, member, v string) []identity.Original {
	var out []identity.Original
	for _, f := range s.files {
		for _, p := range f.parts {
			if p.typ != typ || p.member != "" && !strings.EqualFold(p.member, member) {
				continue
			}
			for _, m := range p.re.FindAllStringSubmatch(v, -1) {
				if m[1] != "" {
					out = append(out, identity.Original{Class: identity.Name, Value: m[1], Shaped: true})
				}
			}
		}
	}
	return out
}

type entry struct {
	Rule
	file, at int
	name     string // the property as the rule writes it
}

// index is one file's rules by name.
type index struct {
	exact    map[string][]entry
	suffixes []entry
}

// Set is the rule files a run applies, base first.
type Set struct {
	files        []File
	idx          []index
	placeholders map[string]bool
	keys         func() *Set
	covered      []string
}

// Covered are the names of the files, sorted, with a rule that base also gives otherwise: base's applies, and the
// file's never takes effect. It is no refusal, so that a base which comes to rule more breaks no roost.
func (s *Set) Covered() []string { return s.covered }

// New is the set of files, applied in the order given. It refuses files whose rules cannot all take effect.
func New(files ...File) (*Set, error) {
	covered, err := check(files)
	if err != nil {
		return nil, err
	}
	s := build(files)
	s.covered = covered
	return s, nil
}

func build(files []File) *Set {
	s := &Set{files: files, idx: make([]index, len(files)), placeholders: map[string]bool{}}
	s.keys = sync.OnceValue(func() *Set {
		return s.reviewing([]string{"CertificateString", "SignatureString", "Subject", "Issuer"}, "Subject", "Issuer")
	})
	for i, f := range files {
		s.idx[i].exact = map[string][]entry{}
		for j, r := range f.Properties {
			e := entry{r, i, j, r.Property}
			e.Property = strings.ToLower(r.Property)
			if r.Suffix {
				s.idx[i].suffixes = append(s.idx[i].suffixes, e)
			} else {
				s.idx[i].exact[e.Property] = append(s.idx[i].exact[e.Property], e)
			}
		}
		for _, p := range f.Placeholders {
			s.placeholders[strings.ToLower(p)] = true
		}
	}
	return s
}

// For is the set the body at url takes, so every reader of a body classes it one way. A Secure Boot key store's
// bodies take a set built once, whose rules on certificates, their subjects and issuers, and signatures, public
// vendor keys, are made review rules, kept and listed; oem is the capture's OEM namespaces.
func (s *Set) For(url string, oem map[string]bool) *Set {
	if keyStore(url, oem) {
		return s.keys()
	}
	return s
}

// keyStore says whether a URL is in a Secure Boot key store: a path below a system's SecureBoot/SecureBootDatabases,
// or its SecureBoot/Oem/<vendor>/Certificates for a vendor among oem; each segment a name, its query and fragment
// aside.
func keyStore(url string, oem map[string]bool) bool {
	if i := strings.IndexAny(url, "?#"); i >= 0 {
		url = url[:i]
	}
	rest, ok := strings.CutPrefix(url, "/redfish/v1/Systems/")
	segs := strings.Split(rest, "/")
	if !ok || len(segs) < 3 || segs[1] != "SecureBoot" {
		return false
	}
	if segs[2] != "SecureBootDatabases" && (segs[2] != "Oem" || len(segs) < 5 || !oem[segs[3]] || segs[4] != "Certificates") {
		return false
	}
	for k, seg := range segs {
		if seg == "." || seg == ".." || seg == "" && k != len(segs)-1 {
			return false
		}
	}
	return true
}

// reviewing is the set with every rule on the named properties made a review rule, those on whole of them
// covering what they hold.
func (s *Set) reviewing(names []string, whole ...string) *Set {
	files := make([]File, len(s.files))
	for i, f := range s.files {
		f.Properties = slices.Clone(f.Properties)
		for j, r := range f.Properties {
			if slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(r.Property, n) }) {
				f.Properties[j].Action, f.Properties[j].Class = ActionReview, ""
				f.Properties[j].whole = slices.ContainsFunc(whole, func(n string) bool {
					return strings.EqualFold(r.Property, n)
				})
			}
		}
		files[i] = f
	}
	return build(files)
}

// Info is a rule file's name, version and the digest of its bytes.
type Info struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	SHA256  string `json:"sha256"`
}

// Files lists the rule files in the set.
func (s *Set) Files() []Info {
	out := make([]Info, len(s.files))
	for i, f := range s.files {
		out[i] = Info{f.Name, f.Version, f.sum}
	}
	return out
}

// better says whether a is chosen over b within one file: an identifier before any other rule, then the typed rule
// and the earlier.
func better(a, b entry) bool {
	if ia, ib := a.identifier(), b.identifier(); ia != ib {
		return ia
	}
	if ta, tb := a.Type != "", b.Type != ""; ta != tb {
		return ta
	}
	return a.at < b.at
}

// lookup is the rule a whole name takes in the file: an exact rule, else a suffix rule, which a name with trailing
// digits takes as well as one without.
func (x *index) lookup(name, typ string, suffixes bool) (entry, bool) {
	var best entry
	found := false
	for _, e := range x.exact[name] {
		if (e.Type == "" || e.Type == typ) && (!found || better(e, best)) {
			best, found = e, true
		}
	}
	if found || !suffixes {
		return best, found
	}
	bare := strings.TrimRight(name, "0123456789")
	for _, e := range x.suffixes {
		if (strings.HasSuffix(name, e.Property) || bare != "" && strings.HasSuffix(bare, e.Property)) &&
			(e.Type == "" || e.Type == typ) && (!found || better(e, best)) {
			best, found = e, true
		}
	}
	return best, found
}

// digitRuns is name with each run of digits as an N, which is how a rule names the number in a dotted name.
func digitRuns(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		if c := name[i]; c >= '0' && c <= '9' {
			if i == 0 || name[i-1] < '0' || name[i-1] > '9' {
				b.WriteByte('n')
			}
			continue
		}
		b.WriteByte(name[i])
	}
	return b.String()
}

// match is the rule a member name takes: each file answers by its own ladder, and a replace rule's answer beats any
// other, then the earlier file's. A dotted name, an attribute such as Users.2.Password, also takes the rule of its
// digit runs read as N, or of its last part; an annotation or an action is read whole, and an action takes no suffix
// rule: it is named for what it does, so a name ending as a credential's says nothing of what it holds.
func (s *Set) match(name, typ string) (entry, bool) {
	name = strings.ToLower(name)
	var best entry
	found := false
	for i := range s.idx {
		if e, ok := s.idx[i].match(name, typ); ok && (!found || !best.identifier() && e.identifier()) {
			best, found = e, true
		}
	}
	return best, found
}

func (x *index) match(name, typ string) (entry, bool) {
	if e, ok := x.lookup(name, typ, !strings.HasPrefix(name, "#")); ok {
		return e, true
	}
	if strings.ContainsAny(name, "@#") || !strings.Contains(name, ".") {
		return entry{}, false
	}
	if e, ok := x.lookup(digitRuns(name), typ, false); ok {
		return e, true
	}
	return x.lookup(name[strings.LastIndexByte(name, '.')+1:], typ, true)
}

// Kind is what a hit is.
type Kind int

const (
	Identify Kind = iota // a value to collect
	Keep                 // a property holding no identifier
	Review               // a property kept and listed for the report
	Plain                // a string a member of the vocabulary class holds alone
)

// Hit is a value or property a rule names. An Identify hit has its original and, for a string, its offset in the
// body, or -1; a Keep hit is at the offset in the body of a kept property's string; a Review hit has its
// property's path, and its string's offset, or -1.
type Hit struct {
	Kind     Kind
	Offset   int
	Original identity.Original
	Fallback bool // the value did not parse as its class and was taken for a serial
	// Names and Index are a Review hit's path: the member names and array indexes as written, and which are indexes.
	// An Identify hit has Names too, valid only while f runs.
	Names []string
	Index []bool
	// Value is a Plain hit's string.
	Value string
	// Rule is the rule an Identify hit's value took.
	Rule Origin
}

// Origin is a rule as its file writes it.
type Origin struct {
	File, Property, Type string
	Suffix               bool
}

func (s *Set) origin(e *entry) Origin {
	return Origin{s.files[e.file].Name, e.name, e.Type, e.Suffix}
}

// Skip says whether a value of class c is no identifier: by its class's floor, a placeholder, or under four ASCII
// letters and digits and runes beyond ASCII.
func (s *Set) Skip(c identity.Class, v string) bool {
	switch c.Floor() {
	case identity.FloorNone:
		return false
	case identity.FloorPlaceholder:
		return s.placeholders[strings.ToLower(v)]
	}
	if s.placeholders[strings.ToLower(v)] {
		return true
	}
	n := 0
	for _, r := range v {
		// A rune beyond ASCII, or a byte that is not UTF-8, may be a letter of a script or an encoding not read.
		if r >= utf8.RuneSelf || unicode.IsLetter(r) || unicode.IsDigit(r) {
			if n++; n >= 4 {
				return false
			}
		}
	}
	return true
}

// Unquote is the value of a JSON string, quotes included, read the one way every reader of a value reads it:
// escapes decoded, an escaped lone surrogate as U+FFFD, and bytes that are not UTF-8 kept as they are.
func Unquote(raw []byte) string {
	if len(raw) < 2 {
		return ""
	}
	in := raw[1 : len(raw)-1]
	if bytes.IndexByte(in, '\\') < 0 {
		return string(in)
	}
	out := make([]byte, 0, len(in))
	for i := 0; i < len(in); i++ {
		if in[i] != '\\' || i+1 == len(in) {
			out = append(out, in[i])
			continue
		}
		i++
		switch c := in[i]; c {
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			r, ok := hex4(in[i+1:])
			if !ok {
				out = append(out, '\\', c)
				continue
			}
			i += 4
			if utf16.IsSurrogate(r) {
				r2, ok := rune(0), false
				if i+2 < len(in) && in[i+1] == '\\' && in[i+2] == 'u' {
					r2, ok = hex4(in[i+3:])
				}
				if d := utf16.DecodeRune(r, r2); ok && d != utf8.RuneError {
					r, i = d, i+6
				} else {
					r = utf8.RuneError
				}
			}
			out = utf8.AppendRune(out, r)
		default:
			out = append(out, c)
		}
	}
	return string(out)
}

func hex4(b []byte) (rune, bool) {
	if len(b) < 4 {
		return 0, false
	}
	v, err := strconv.ParseUint(string(b[:4]), 16, 16)
	return rune(v), err == nil
}

// TypeOf is the last part of the resource's @odata.type, after its version.
func TypeOf(body []byte) (string, error) {
	d := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	tok, err := d.ReadToken()
	if err != nil {
		return "", err
	}
	if tok.Kind() != '{' {
		return "", nil
	}
	typ := ""
	for d.PeekKind() != '}' {
		name, err := d.ReadToken()
		if err != nil {
			return "", err
		}
		if name.String() == "@odata.type" && d.PeekKind() == '"' {
			v, err := d.ReadToken()
			if err != nil {
				return "", err
			}
			if typ == "" {
				typ = strings.TrimPrefix(v.String(), "#")
				typ = typ[strings.LastIndexByte(typ, '.')+1:]
			}
			continue
		}
		if err := d.SkipValue(); err != nil {
			return "", err
		}
	}
	return typ, nil
}

// collect is every value body's properties hold that the set classes, in document order.
func (s *Set) collect(body []byte) ([]identity.Original, error) {
	var out []identity.Original
	_, err := s.Walk(body, func(h Hit) {
		if h.Kind == Identify {
			out = append(out, h.Original)
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

type walker struct {
	s     *Set
	typ   string
	d     *jsontext.Decoder
	f     func(Hit)
	leaf  func(Leaf) error
	names []string
	index []bool
	plain bool
	// pend is the string or number just read, held until the hits of its member are reported.
	pend     Leaf
	pending  bool
	leafFail error
}

// Leaf is a member name, string or number of a body, with the path to it: the member names and array indexes as
// written, a name's own among them, and which segments are indexes. The paths are valid only while the callback runs.
type Leaf struct {
	Start, End   int // the span in the body, quotes included
	Name, Number bool
	// Ruled says a string or number is under a rule of any action, its member's own or one it inherits.
	Ruled bool
	Names []string
	Index []bool
}

// Walk reports to f each classed value and each kept or review property of the body, in document order, and
// returns the body's resource type. A rule on a member holding an object or array classes every string inside
// it, but for annotations and members a rule of their own names.
func (s *Set) Walk(body []byte, f func(Hit)) (string, error) { return s.Scan(body, false, f, nil) }

// WalkAll is Walk, but it reports as well each string no rule classes as an identifier that a member holds alone.
func (s *Set) WalkAll(body []byte, f func(Hit)) (string, error) { return s.Scan(body, true, f, nil) }

// Scan is Walk and WalkAll in one pass: it also calls leaf, if given, with each member name, string and number, in
// order, a string or number after the hits of its member. A set reads one JSON value and refuses what follows it, and
// refuses a body whose root object is cut short before any leaf, as its type is read first. A nil set holds no rule
// and gives no type; it reads every value of the body, and as far as it reads as JSON, so a cut gives its leaves up
// to it.
func (s *Set) Scan(body []byte, plain bool, f func(Hit), leaf func(Leaf) error) (string, error) {
	typ := ""
	if s != nil {
		var err error
		if typ, err = TypeOf(body); err != nil {
			return "", errRefused
		}
	}
	return s.ScanAs(body, typ, plain, f, leaf)
}

// ScanAs is Scan for a body whose type the caller has read.
func (s *Set) ScanAs(body []byte, typ string, plain bool, f func(Hit), leaf func(Leaf) error) (string, error) {
	if f == nil {
		f = func(Hit) {}
	}
	w := &walker{s: s, typ: typ, f: f, plain: plain, leaf: leaf,
		d: jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))}
	err := w.run()
	if w.leafFail != nil {
		return "", w.leafFail
	}
	if err != nil {
		return "", errRefused
	}
	return typ, nil
}

func (w *walker) run() error {
	for w.d.PeekKind() != 0 {
		if _, err := w.value(nil, false); err != nil {
			return err
		}
		if err := w.flush(); err != nil {
			return err
		}
		if w.s != nil {
			break
		}
	}
	if _, err := w.d.ReadToken(); err != io.EOF {
		return errRefused
	}
	return nil
}

// flush reports the string or number last read, if it is not yet.
func (w *walker) flush() error {
	if !w.pending {
		return nil
	}
	w.pending = false
	if w.leaf == nil {
		return nil
	}
	w.pend.Names, w.pend.Index = w.names, w.index
	if err := w.leaf(w.pend); err != nil {
		w.leafFail = err
		return err
	}
	return nil
}

// value reads one value under rule r, nil for none; direct says it is the value of r's own member. It returns
// the offset of a string read, or -1.
func (w *walker) value(r *entry, direct bool) (int, error) {
	switch w.d.PeekKind() {
	case '{':
		if _, err := w.d.ReadToken(); err != nil {
			return -1, err
		}
		for w.d.PeekKind() != '}' {
			raw, err := w.d.ReadValue()
			if err != nil {
				return -1, err
			}
			name := Unquote(raw)
			w.names, w.index = append(w.names, name), append(w.index, false)
			if w.leaf != nil {
				end := int(w.d.InputOffset())
				if err := w.leaf(Leaf{Start: end - len(raw), End: end, Name: true, Names: w.names, Index: w.index}); err != nil {
					w.leafFail = err
					return -1, err
				}
			}
			next, own := r, false
			if strings.HasPrefix(name, "@") {
				next = nil
			}
			var e entry
			ok := false
			if w.s != nil {
				e, ok = w.s.match(name, w.typ)
			}
			// A rule of another file takes over from the one it inherits only to tighten it, or to give an earlier
			// file's class.
			ok = ok && (r == nil || r.file == e.file || e.identifier() && (!r.identifier() || e.file < r.file))
			switch {
			case r != nil && r.whole && (!ok || e.Class != string(identity.Secret)):
				// What a key store's subject or issuer holds is listed with it, whatever rules its members have.
			case ok && e.Members != nil:
				// A rule on some members keeps no value of its own, and reads only the resource's own member.
				next = nil
				if len(w.names) == 1 && name == e.name {
					next = &e
				}
			case ok:
				next, own = &e, true
			case r != nil && r.Members != nil:
				if own = len(w.names) == 2 && slices.Contains(r.Members, name) && w.d.PeekKind() == '"'; !own {
					next = nil
				}
			}
			at, err := w.value(next, own)
			if err != nil {
				return -1, err
			}
			if own {
				switch next.Action {
				case ActionKeep:
					if at >= 0 {
						w.f(Hit{Kind: Keep, Offset: at})
					}
				case ActionReview:
					w.f(Hit{Kind: Review, Offset: at, Names: slices.Clone(w.names),
						Index: slices.Clone(w.index)})
				}
			}
			if err := w.flush(); err != nil {
				return -1, err
			}
			w.names, w.index = w.names[:len(w.names)-1], w.index[:len(w.index)-1]
		}
		_, err := w.d.ReadToken()
		return -1, err
	case '[':
		if _, err := w.d.ReadToken(); err != nil {
			return -1, err
		}
		for i := 0; w.d.PeekKind() != ']'; i++ {
			if w.d.PeekKind() == 0 {
				return -1, io.ErrUnexpectedEOF
			}
			w.names, w.index = append(w.names, strconv.Itoa(i)), append(w.index, true)
			if _, err := w.value(r, false); err != nil {
				return -1, err
			}
			if err := w.flush(); err != nil {
				return -1, err
			}
			w.names, w.index = w.names[:len(w.names)-1], w.index[:len(w.index)-1]
		}
		_, err := w.d.ReadToken()
		return -1, err
	case '"':
		raw, err := w.d.ReadValue()
		if err != nil {
			return -1, err
		}
		at := int(w.d.InputOffset()) - len(raw)
		w.pend, w.pending = Leaf{Start: at, End: at + len(raw), Ruled: r != nil}, true
		if r == nil || !r.identifier() {
			if w.plain && direct && r != nil && r.Action == ActionVocabulary {
				w.f(Hit{Kind: Plain, Value: Unquote(raw), Offset: at})
			}
			return at, nil
		}
		v := Unquote(raw)
		if w.s.short(r.Rule, v) {
			w.f(Hit{Kind: Review, Offset: at, Names: slices.Clone(w.names), Index: slices.Clone(w.index)})
			return at, nil
		}
		if o, fb, ok := w.s.classify(r.Rule, v); ok {
			w.f(Hit{Kind: Identify, Original: o, Fallback: fb, Offset: at, Names: w.names, Rule: w.s.origin(r)})
			if o.Class != identity.Name || !strings.Contains(v, "://") {
				return at, nil
			}
			if h, _, ok := w.s.classify(Rule{Class: string(identity.Name)}, Host(v)); ok {
				w.f(Hit{Kind: Identify, Original: h, Offset: -1, Names: w.names, Rule: w.s.origin(r)})
			}
		}
		return at, nil
	case '0':
		raw, err := w.d.ReadValue()
		if err != nil {
			return -1, err
		}
		end := int(w.d.InputOffset())
		w.pend, w.pending = Leaf{Start: end - len(raw), End: end, Number: true, Ruled: r != nil}, true
		// A number keeps its type, so whatever the rule's class it is drawn as a serial of digits; under a timestamp
		// rule it is an epoch, which only a shift moves.
		o := identity.Original{Class: identity.Serial, Value: string(raw), Number: true}
		if r != nil && r.Class == string(identity.Timestamp) {
			o.Class = identity.Timestamp
		}
		if r != nil && r.identifier() && (o.Class == identity.Timestamp || !w.s.Skip(identity.Serial, o.Value)) {
			w.f(Hit{Kind: Identify, Original: o, Offset: -1, Names: w.names, Rule: w.s.origin(r)})
		}
		return -1, nil
	case 0:
		_, err := w.d.ReadToken()
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return -1, err
	}
	_, err := w.d.ReadToken()
	return -1, err
}

func isName(v string) bool {
	if v == "" || len(v) > 253 {
		return false
	}
	labels := strings.Split(v, ".")
	for _, l := range labels {
		if l == "" || strings.Trim(l, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") != "" {
			return false
		}
	}
	last := labels[len(labels)-1]
	return strings.ContainsAny(last, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
}

// Host is the host a URL or a host and port names, without brackets; empty for none.
func Host(target string) string {
	t := target
	if i := strings.Index(t, "://"); i >= 0 {
		t = t[i+3:]
	}
	if i := strings.IndexAny(t, "/?#"); i >= 0 {
		t = t[:i]
	}
	if at := strings.LastIndexByte(t, '@'); at >= 0 {
		t = t[at+1:]
	}
	if strings.HasPrefix(t, "[") {
		if j := strings.IndexByte(t, ']'); j > 0 {
			return t[1:j]
		}
		return ""
	}
	if h, _, err := net.SplitHostPort(t); err == nil {
		return h
	}
	return t
}

// address classes v under a rule of class ip or name: an address, a name, or neither (ok false, a serial).
func address(v string) (c identity.Class, kept, ok bool) {
	if a, _, _, ok := identity.ParseAddr(v); ok {
		return identity.IP, identity.Kept(a), true
	}
	if isName(v) {
		return identity.Name, false, true
	}
	return "", false, false
}

// short says whether a string under rule r is an original too short to draw, which is kept where it stands and
// listed: one to three letters and digits, no placeholder, and no address.
func (s *Set) short(r Rule, v string) bool {
	if v == "" || s.placeholders[strings.ToLower(v)] {
		return false
	}
	if !identity.Class(r.Class).ListsShort() {
		return false
	}
	if _, _, _, ok := identity.ParseAddr(v); ok {
		return false
	}
	return s.Skip(identity.Serial, v) && strings.ContainsFunc(v, func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r)
	})
}

// classify is the original a string under rule r holds, whether it fell back to a serial, and whether it is
// collected at all.
func (s *Set) classify(r Rule, v string) (o identity.Original, fallback, collect bool) {
	if v == "" {
		return o, false, false
	}
	c := identity.Class(r.Class)
	if plain, ok := identity.Unpad(v); ok && (c == identity.IP || c == identity.Name) {
		v = plain
	}
	o = identity.Original{Class: c, Value: v, Prefix: r.Prefix, Domain: r.Domain, Shaped: r.Image, Image: r.Image}
	switch c {
	case identity.Freetext:
		return o, false, false
	case identity.MAC, identity.UUID:
		digits, err := identity.Notations(c, v)
		if err != nil {
			o.Class, fallback = identity.Serial, true
		} else if d := identity.Hex(digits[0]); strings.Trim(d, "0") == "" || strings.Trim(d, "f") == "" {
			return o, false, false
		}
	case identity.IP, identity.Name:
		got, kept, ok := address(v)
		switch {
		case !ok && c == identity.Name:
		case !ok:
			o.Class, fallback = identity.Serial, true
		case kept:
			return o, false, false
		default:
			o.Class = got
		}
	case identity.Cert:
		if _, err := identity.Notations(c, v); err != nil {
			o.Class = identity.Secret
		}
	}
	if len(v) > MaxValue {
		o.Class, fallback = identity.Secret, false
	}
	if s.Skip(o.Class, v) {
		return o, false, false
	}
	if o.Class != identity.Serial {
		o.Prefix = ""
	}
	if o.Class != identity.Name {
		o.Domain = false
	}
	return o, fallback, true
}
