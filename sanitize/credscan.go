// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"bytes"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/rules"
)

// credMatcher is the matcher of a finding of a value a credential's name holds and no rule classes.
const credMatcher = "credential"

var (
	// secretEnds are the words that make a name that ends in one, digits after it aside, read as a credential's: elsewhere
	// in a name they tell of a keyboard or a cookie's setting.
	secretEnds = []string{"key", "keys", "cookie", "cookies"}
	// secretLastWords are read only as a name's last word, since words such as compass end in them.
	secretLastWords = []string{"pass", "pw", "passcode"}
	// secretOwners are the words after which one of secretLastWords is a word of its own in any case: bindpw is, bypass is not.
	secretOwners = []string{"account", "admin", "administrator", "auth", "bind", "bios", "bmc", "ftp", "guest", "http", "https",
		"ipmi", "kvm", "ldap", "login", "mail", "operator", "priv", "proxy", "radius", "root", "service", "smtp", "snmp", "sql",
		"ssh", "supervisor", "user", "vnc", "web", "wifi"}
	// flagEnds end the names of members that say what kind of value they hold: a flag, a state, a setting.
	flagEnds = []string{"status", "policy", "mode", "state", "type", "required", "enabled", "support", "layout"}
	// measureEnds end the names of numbers that measure or count, which no number of a credential's is.
	measureEnds = []string{"length", "count", "days", "seconds", "minutes", "timeout", "port"}
)

func endsAny(n string, ends []string) bool {
	return slices.ContainsFunc(ends, func(e string) bool { return strings.HasSuffix(n, e) })
}

// labels says whether a member's name says that it describes the credential it stands under: a licence's name, or a date,
// which Update is not. Name alone says nothing: a community string is its Name.
func labels(name string) bool {
	low := strings.ToLower(name)
	return strings.HasSuffix(low, "licensename") || low == "date" || strings.HasSuffix(low, "_date") ||
		strings.HasSuffix(name, "Date")
}

// credMember says whether a member name, case aside, reads as a credential's: it holds a credential word, ends in one of
// secretEnds or in one of secretLastWords, with any digits after, or is pass; and it does not end as the name of a flag,
// a state or a setting does.
func credMember(name string) bool {
	n := strings.ToLower(name)
	if endsAny(n, flagEnds) {
		return false
	}
	const digits = "0123456789"
	return endsAny(strings.TrimRight(n, digits), secretEnds) || endsInWord(strings.TrimRight(name, digits)) ||
		credential.Named(credential.Member, name)
}

// endsInWord says whether a name's last word is one of secretLastWords: it starts the name, or follows what is no letter
// or one of secretOwners, or starts with a capital where the word before it ends. ByPass is bypass.
func endsInWord(name string) bool {
	return slices.ContainsFunc(secretLastWords, func(w string) bool {
		i := len(name) - len(w)
		if i < 0 || !strings.EqualFold(name[i:], w) {
			return false
		}
		if i == 0 || !isLetter(name[i-1]) || endsAny(strings.ToLower(name[:i]), secretOwners) {
			return true
		}
		starts := isUpper(name[i]) && (!isUpper(name[i-1]) || !isUpper(name[i+1]))
		return starts && !strings.HasSuffix(strings.ToLower(name), "bypass")
	})
}

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }

func isLetter(c byte) bool { return isUpper(c) || c >= 'a' && c <= 'z' }

// named says whether a path segment is a member's own name: no annotation, which describes its member, and no
// action, which is named for what it does.
func named(seg string) bool { return !strings.ContainsAny(seg, "@#") }

// standard says whether segment i of path is a property name the schemas give, spelled as they spell it, where a
// resource's own members stand: under its Attributes or its Oem a vendor names members as it likes.
func (s *scanner) standard(path []string, index []bool, i int) bool {
	if !s.props.Has(path[i]) {
		return false
	}
	for k := range i {
		if !index[k] && (path[k] == "Attributes" || path[k] == "Oem") {
			return false
		}
	}
	return true
}

// credential is the member name a value at path is held under, past array indexes, and whether the value is a
// credential's: that member is named and does not end as a flag's name does, and it or a named member it is under
// reads as a credential's by credMember and is no standard property name, which base rules by what its schema says it
// holds. A member that labels what it is under is judged by its own name alone.
func (s *scanner) credential(path []string, index []bool) (string, bool) {
	n := len(path) - 1
	for n >= 0 && index[n] {
		n--
	}
	if n < 0 || !named(path[n]) || endsAny(strings.ToLower(path[n]), flagEnds) {
		return "", false
	}
	label := labels(path[n])
	for i := n; i >= 0 && (i == n || !label); i-- {
		if !index[i] && named(path[i]) && credMember(path[i]) && !s.standard(path, index, i) {
			return path[n], true
		}
	}
	return path[n], false
}

// secretLike says whether a string could be a credential: four letters or digits at least, as an identifier's floor
// is, so a switch's word or a key's label such as On or F12 is none.
func secretLike(v string) bool { return holdsWritten(v, 4) }

// holdsWritten says whether a string holds n letters or digits at least; a mask holds none.
func holdsWritten(v string, n int) bool {
	for _, r := range v {
		if r >= utf8.RuneSelf || unicode.IsLetter(r) || unicode.IsDigit(r) {
			if n--; n == 0 {
				return true
			}
		}
	}
	return false
}

// secretNumber says whether a number under the member name could be a credential: a whole number of four digits at
// least, under a name that does not say it measures or counts.
func secretNumber(name, raw string) bool {
	digits := strings.TrimPrefix(raw, "-")
	return len(digits) >= 4 && strings.Trim(digits, "0123456789") == "" && !endsAny(strings.ToLower(name), measureEnds)
}

// told is what a member beside a value tells of it, where the value's own member says nothing.
type told uint8

const (
	toldPassword told = iota + 1 // an attribute's Type of Password, of its value in a registry
	toldPair                     // a credential's name, of the Value it is paired with
	toldTyped                    // a registry's Type of Password, of the attribute it is the value of
	toldUnder                    // the same, of the attribute whose value, an array or an object, holds it
)

// object is an open object of a document, or an array, by the segment it stands under, with what its members so far tell.
type object struct {
	seg             string
	secret, counted bool // its Name reads as a credential's, or as that of what measures or counts one
	password        bool // its Type is Password
	values, digits  []int
	given           []int // its CurrentValue and DefaultValue
	bios            bool  // its type is a Bios's
	registry        string
	attrs           []attrValue // what its Attributes hold under a name a registry types Password
}

// attrValue is a string or number of an attribute's value, by its offset; under says an array or an object holds it.
type attrValue struct {
	name  string
	at    int
	under bool
}

// judge reads a document once, keeping what is told of the objects open alone: out are the values told to be credentials,
// by offset.
type judge struct {
	*attrIndex
	request bool // the document is a request's body, which may set attributes with no type of its own
	open    []object
	out     map[int]told
}

// told are the values of a document that something beside them tells are credentials, by offset; raw says the
// document's words are its own, which pair nothing and set no attribute. They are the string Value of each object whose
// Name, Key or AttributeName, their first letter small or not, reads as a credential's, but for one of digits alone beside
// a name that measures or counts; the strings a registry gives as an attribute's current or default value, where the
// attribute's Type is Password; and each string and number of the value of an attribute its registry types so, in a Bios
// wherever it stands, in any object that names a registry held, and in a request.
func (a *attrIndex) told(data []byte, raw, request bool) map[int]told {
	j := judge{attrIndex: a, request: request, out: map[int]told{}}
	j.read(data, raw)
	return j.out
}

func (j *judge) read(data []byte, raw bool) {
	pairs := !raw && (bytes.Contains(data, []byte(`"Value"`)) || bytes.Contains(data, []byte(`"value"`)))
	typed := !raw && j.sets(data)
	if !pairs && !typed && !bytes.Contains(data, []byte(`"Password"`)) {
		return
	}
	_ = eachJSONString(data, func(l rules.Leaf) error {
		n := len(l.Names)
		if n == 0 {
			return nil
		}
		o := j.holder(l)
		if l.Name {
			return nil
		}
		for k := 0; typed && k < n-1; k++ {
			if name := l.Names[k+1]; l.Names[k] == "Attributes" && !l.Index[k+1] && j.typed.names[name] {
				j.open[k].attrs = append(j.open[k].attrs, attrValue{name, l.Start, k+2 < n})
			}
		}
		if l.Number || l.Index[n-1] {
			return nil
		}
		v := data[l.Start:l.End]
		switch l.Names[n-1] {
		case "Name", "name", "Key", "key", "AttributeName", "attributeName":
			if name := rules.Unquote(v); named(name) && credMember(name) {
				counts := endsAny(strings.ToLower(name), measureEnds)
				o.counted, o.secret = o.counted || counts, o.secret || !counts
			}
		case "Value", "value":
			switch {
			case !pairs:
			case digits(rules.Unquote(v)):
				o.digits = append(o.digits, l.Start)
			default:
				o.values = append(o.values, l.Start)
			}
		case "Type":
			o.password = o.password || rules.Unquote(v) == "Password"
		case "CurrentValue", "DefaultValue":
			o.given = append(o.given, l.Start)
		case "@odata.type":
			typ := strings.TrimPrefix(rules.Unquote(v), "#")
			o.bios = o.bios || typ[strings.LastIndexByte(typ, '.')+1:] == "Bios"
		case "AttributeRegistry":
			o.registry = rules.Unquote(v)
		}
		return nil
	})
	j.settle(0)
}

// holder is the object or array that holds l; those l is outside of are settled.
func (j *judge) holder(l rules.Leaf) *object {
	if len(j.open) == 0 {
		j.enter("")
	}
	k, up := 0, len(l.Names)-1
	for k < up && k+1 < len(j.open) && j.open[k+1].seg == l.Names[k] {
		k++
	}
	j.settle(k + 1)
	for ; k < up; k++ {
		j.enter(l.Names[k])
	}
	return &j.open[up]
}

// enter opens an object, in the room of one settled where there is one.
func (j *judge) enter(seg string) {
	j.open = slices.Grow(j.open, 1)[:len(j.open)+1]
	o := &j.open[len(j.open)-1]
	*o = object{seg: seg, values: o.values[:0], digits: o.digits[:0], given: o.given[:0],
		attrs: o.attrs[:0]}
}

// settle closes the objects from the nth open on.
func (j *judge) settle(n int) {
	tell := func(what told, at []int) {
		for _, a := range at {
			j.out[a] = what
		}
	}
	for i, o := range j.open[n:] {
		if o.bios || i+n == 0 && j.request || len(j.copiesOf(o.registry)) > 0 {
			for _, v := range o.attrs {
				if j.password(o.registry, v.name) {
					j.out[v.at] = toldTyped
					if v.under {
						j.out[v.at] = toldUnder
					}
				}
			}
		}
		if o.secret || o.counted {
			tell(toldPair, o.values)
		}
		if o.secret {
			tell(toldPair, o.digits)
		}
		if o.password {
			tell(toldPassword, o.given)
		}
	}
	j.open = j.open[:n]
}

// passwordAttrs are the names of the attributes that an attribute registry of the capture types Password, whichever
// copy does and whatever another says.
type passwordAttrs struct {
	names map[string]bool
	bytes int
}

// read adds the attributes a body gives where a registry gives them, whatever the body's type, as far as it reads as
// JSON. It refuses more than a collector holds: a name left out would leave a password unseen.
func (p *passwordAttrs) read(data []byte) error {
	if !bytes.Contains(data, []byte(`"Password"`)) {
		return nil
	}
	var at, name string
	typed := false
	err := eachJSONString(data, func(l rules.Leaf) error {
		n := l.Names
		if l.Name || l.Number || len(n) != 4 || n[0] != "RegistryEntries" || n[1] != "Attributes" || !l.Index[2] {
			return nil
		}
		if n[2] != at {
			at, name, typed = n[2], "", false
		}
		switch n[3] {
		case "AttributeName":
			name = rules.Unquote(data[l.Start:l.End])
		case "Type":
			typed = typed || rules.Unquote(data[l.Start:l.End]) == "Password"
		}
		if !typed || name == "" || p.names[name] {
			return nil
		}
		if p.bytes += len(name); len(p.names) >= maxMembers || p.bytes > maxValueBytes {
			return errTooMany
		}
		if p.names == nil {
			p.names = map[string]bool{}
		}
		p.names[name] = true
		return nil
	})
	if errors.Is(err, errTooMany) {
		return err
	}
	return nil
}

// attrIndex is what the first pass reads of the attribute registries, registry files and Bios bodies, by which a Bios
// attribute's enumerated value, or a password, is told; attrLeft is what more it may keep of them, in bytes, and attrOver says
// it has passed its bound.
type attrIndex struct {
	typed      passwordAttrs
	registries []attrRegistry
	byID       map[string][]int
	byURL      map[string][]int
	locations  map[string][]string
	attrFiles  map[string]string
	attrLeft   int
	attrOver   bool
}

func newAttrIndex() *attrIndex {
	return &attrIndex{byID: map[string][]int{}, byURL: map[string][]int{}, locations: map[string][]string{},
		attrFiles: map[string]string{}, attrLeft: maxAttrBytes}
}

// learn reads, in the first pass, a body of type typ, as far as it reads, served at url as file.
func (a *attrIndex) learn(typ, file, url string, data []byte) error {
	a.attributes(typ, file, url, data)
	return a.typed.read(data)
}

// sets says whether a document may hold the value of an attribute some registry types Password.
func (a *attrIndex) sets(data []byte) bool {
	return len(a.typed.names) > 0 && bytes.Contains(data, []byte(`"Attributes"`))
}

// password says whether the attribute name is a password's where the registry named is its own: as the copies of that
// registry type it, any of them, and where none held does, as any registry does.
func (a *attrIndex) password(registry, name string) bool {
	typed := false
	for _, k := range a.copiesOf(registry) {
		t, ok := a.registries[k].types[name]
		if t == "Password" {
			return true
		}
		typed = typed || ok
	}
	return a.typed.names[name] && (!typed || a.attrOver)
}

// credNote is a credential finding's context: what the value is and its length, never any of it.
func credNote(number bool, n int, registry bool) string {
	switch {
	case registry:
		return "a string of " + strconv.Itoa(n) + " bytes a registry gives as a password's value"
	case number:
		return "a number of " + strconv.Itoa(n) + " digits under a credential-like name no rule classes"
	}
	return "a string of " + strconv.Itoa(n) + " bytes under a credential-like name no rule classes"
}

// typedNote is credNote for the value of an attribute a registry types Password, whose own name says nothing.
func typedNote(number bool, n int) string {
	what := "a string of " + strconv.Itoa(n) + " bytes"
	if number {
		what = "a number of " + strconv.Itoa(n) + " digits"
	}
	return what + " under an attribute a registry types Password"
}

// pairNote is credNote for the Value paired with a credential's name.
func pairNote(n int) string {
	return "a string of " + strconv.Itoa(n) + " bytes paired with a credential-like name"
}

// addCred records a credential finding of a value of n bytes, at an offset in the string at w, held under the member
// name, which a waiver must give to waive it, with the length.
func (s *scanner) addCred(w where, name string, at, n int, note string) error {
	from := len(s.raw)
	if err := s.add(w.file, w.path, w.index, at, n, credMatcher, kindScan, note); err != nil {
		return err
	}
	if len(s.raw) > from {
		s.raw[from].name = name
	}
	return nil
}

// maxAttrBytes bounds the memory the first pass keeps of registries, registry files and Bios bodies. A kept string
// costs attrCost beyond its bytes, its header and its slot in a map, and an attribute its own map of values besides,
// mapCost: no less than the runtime takes, so what is kept stays under the bound whatever the registry's shape. Once a
// body would pass the bound, no value is exempt anywhere in the capture.
const (
	maxAttrBytes = 16 << 20
	attrCost     = 32
	mapCost      = 256
)

// errAttrBound stops the reading of a body once what it keeps passes the bound.
var errAttrBound = errors.New("the attribute registries pass their bound")

// spend takes n bytes and a string's cost from what the first pass may keep, and says whether they were left; once
// they were not, nothing is.
func (s *attrIndex) spend(n int) bool {
	if s.attrOver || n+attrCost > s.attrLeft {
		s.attrOver = true
		return false
	}
	s.attrLeft -= n + attrCost
	return true
}

// enumerations are an attribute registry's Enumeration attributes, each with the values it lists.
type enumerations map[string]map[string]bool

// attrRegistry is what the first pass keeps of an attribute registry: the type of each attribute, as typeWord gives
// it, and its enumerations.
type attrRegistry struct {
	types  map[string]string
	listed enumerations
}

// typeWords are the attribute types a reason may name; any other is other, so a reason never quotes a registry.
var typeWords = []string{"Enumeration", "String", "Integer", "Boolean", "Password"}

// typeWord is the word kept for a type read, one of typeWords' own strings, so nothing read is kept.
func typeWord(t string) string {
	if i := slices.Index(typeWords, t); i >= 0 {
		return typeWords[i]
	}
	return "other"
}

// attrEntry is the attribute of a registry being read: its name, its type and the values it lists.
type attrEntry struct {
	at, name, typ string
	values        []string
}

// attributes reads, in the first pass, a body of type typ, served at url as file, for what tells a Bios attribute's
// enumerated value from a credential: the name of the registry a Bios body names, the locations a registry file
// gives for a registry's name, and the values an attribute registry lists for each Enumeration attribute, kept by its
// Id and by where it is served, with every attribute's type; a body of another type, or of none, is a registry
// too where it gives attributes as one does. Everything kept is charged as it is read. A body that does
// not read whole gives none, but a Bios body is noted as one.
func (s *attrIndex) attributes(typ, file, url string, data []byte) {
	if typ != "Bios" && typ != "MessageRegistryFile" && typ != "AttributeRegistry" {
		if !bytes.Contains(data, []byte(`"RegistryEntries"`)) {
			return
		}
		typ = "AttributeRegistry"
	}
	var id, registry, bios string
	var uris []string
	listed, types := enumerations{}, map[string]string{}
	var cur attrEntry
	// settle adds the attribute read to listed: an attribute the registry gives another type anywhere is none.
	settle := func() error {
		e := cur
		cur = attrEntry{}
		if e.name == "" {
			return nil
		}
		was, seen := types[e.name]
		if !seen && !s.spend(len(e.name)) {
			return errAttrBound
		}
		if !seen || was == "Enumeration" || e.typ == "Password" {
			types[e.name] = typeWord(e.typ)
		}
		if types[e.name] != "Enumeration" {
			delete(listed, e.name)
			return nil
		}
		if listed[e.name] == nil {
			if !s.spend(mapCost) {
				return errAttrBound
			}
			listed[e.name] = map[string]bool{}
		}
		for _, v := range e.values {
			listed[e.name][v] = true
		}
		return nil
	}
	// A string is charged as written, which is never shorter than it reads, before it is read.
	text := func(l rules.Leaf) (string, error) {
		if !s.spend(l.End - l.Start) {
			return "", errAttrBound
		}
		return rules.Unquote(data[l.Start:l.End]), nil
	}
	err := eachJSONString(data, func(l rules.Leaf) error {
		p, x := l.Names, l.Index
		if l.Name || l.Number || len(p) == 0 {
			return nil
		}
		var err error
		switch {
		case typ == "Bios" && len(p) == 1 && p[0] == "AttributeRegistry":
			bios, err = text(l)
		case typ == "MessageRegistryFile" && len(p) == 1 && p[0] == "Registry":
			registry, err = text(l)
		case typ == "MessageRegistryFile" && len(p) == 3 && p[0] == "Location" && x[1] && p[2] == "Uri":
			var u string
			u, err = text(l)
			uris = append(uris, u)
		case typ != "AttributeRegistry":
		case len(p) == 1 && p[0] == "Id":
			id, err = text(l)
		case len(p) < 4 || p[0] != "RegistryEntries" || p[1] != "Attributes" || !x[2]:
		default:
			if p[2] != cur.at {
				err = settle()
				cur.at = p[2]
			}
			switch {
			case err != nil:
			case len(p) == 4 && p[3] == "AttributeName":
				cur.name = rules.Unquote(data[l.Start:l.End])
			case len(p) == 4 && p[3] == "Type":
				if cur.typ != "Password" {
					cur.typ = rules.Unquote(data[l.Start:l.End])
				}
			case len(p) == 6 && p[3] == "Value" && x[4] && p[5] == "ValueName":
				var v string
				v, err = text(l)
				cur.values = append(cur.values, v)
			}
		}
		return err
	})
	if err == nil {
		err = settle()
	}
	if typ == "Bios" {
		s.attrFiles[file] = bios
	}
	if err != nil {
		return
	}
	switch {
	case typ == "Bios":
	case typ == "MessageRegistryFile":
		s.locations[registry] = append(s.locations[registry], uris...)
	case typ == "AttributeRegistry" && s.spend(0):
		s.registries = append(s.registries, attrRegistry{types, listed})
		s.byID[id] = append(s.byID[id], len(s.registries)-1)
		u := pathOf(url)
		if s.spend(len(u)) {
			s.byURL[u] = append(s.byURL[u], len(s.registries)-1)
		}
	}
}

// copiesOf are the registries of the name a Bios body gives: every copy of that Id the capture holds, else every one the
// registry files locate for the name, each copy of each. There are none for a body that names none the capture
// holds, nor for a name located where no registry is.
func (s *attrIndex) copiesOf(name string) []int {
	if name == "" {
		return nil
	}
	copies := s.byID[name]
	if len(copies) == 0 {
		for _, u := range s.locations[name] {
			at := s.byURL[pathOf(u)]
			if len(at) == 0 {
				return nil
			}
			copies = append(copies, at...)
		}
	}
	return copies
}

// unlisted is why string v, at /Attributes/name of the Bios body file, is no value the body's registry lists for the
// Enumeration attribute it is, empty when it is one: every copy must list it, and once the bound was passed none
// does. The words are fixed and name nothing read.
func (s *attrIndex) unlisted(file, name, v string) string {
	if s.attrOver {
		return "registry bound passed"
	}
	copies := s.copiesOf(s.attrFiles[file])
	if len(copies) == 0 {
		return "no attribute registry found"
	}
	why := func(r attrRegistry) string {
		switch t, ok := r.types[name]; {
		case !ok:
			return "registry lacks the attribute"
		case t != "Enumeration":
			return "registry types it " + t
		case !r.listed[name][v]:
			return "value not listed"
		}
		return ""
	}
	first := why(s.registries[copies[0]])
	for _, k := range copies[1:] {
		if why(s.registries[k]) != first {
			return "registry copies disagree"
		}
	}
	return first
}
