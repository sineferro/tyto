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

	"github.com/sineferro/tyto/internal/rules"
)

// credMatcher is the matcher of a finding of a value a credential's name holds and no rule classes.
const credMatcher = "credential"

var (
	// credWords are the words a member name holds that make it read as a credential's.
	credWords = []string{"password", "passwd", "pwd", "passphrase", "secret", "token", "community", "credential",
		"authorization", "psk"}
	// flagEnds end the names of members that say what kind of value they hold: a flag, a state, a setting.
	flagEnds = []string{"status", "policy", "mode", "state", "type", "required", "enabled", "support", "layout"}
	// measureEnds end the names of numbers that measure or count, which no number of a credential's is.
	measureEnds = []string{"length", "count", "days", "seconds", "minutes", "timeout", "port"}
)

func endsAny(n string, ends []string) bool {
	return slices.ContainsFunc(ends, func(e string) bool { return strings.HasSuffix(n, e) })
}

// credMember says whether a member name, case aside, reads as a credential's: it holds a credential word, ends in key
// or keys with any digits after, or is pass; and it does not end as the name of a flag, a state or a setting does.
// A key is read only as an ending, since names such as a keyboard's or a key's type hold it elsewhere.
func credMember(name string) bool {
	n := strings.ToLower(name)
	if endsAny(n, flagEnds) {
		return false
	}
	bare := strings.TrimRight(n, "0123456789")
	return n == "pass" || strings.HasSuffix(bare, "key") || strings.HasSuffix(bare, "keys") ||
		slices.ContainsFunc(credWords, func(w string) bool { return strings.Contains(n, w) })
}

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
// holds.
func (s *scanner) credential(path []string, index []bool) (string, bool) {
	n := len(path) - 1
	for n >= 0 && index[n] {
		n--
	}
	if n < 0 || !named(path[n]) || endsAny(strings.ToLower(path[n]), flagEnds) {
		return "", false
	}
	for i := n; i >= 0; i-- {
		if !index[i] && named(path[i]) && credMember(path[i]) && !s.standard(path, index, i) {
			return path[n], true
		}
	}
	return path[n], false
}

// secretLike says whether a string could be a credential: four letters or digits at least, as an identifier's floor
// is, so a switch's word or a key's label such as On or F12 is none.
func secretLike(v string) bool {
	n := 0
	for _, r := range v {
		if r >= utf8.RuneSelf || unicode.IsLetter(r) || unicode.IsDigit(r) {
			if n++; n >= 4 {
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

// passwordValues are the offsets in a body of the strings a registry gives as an attribute's current or default
// value, where the attribute's Type is Password: values no member name says are a credential's.
func passwordValues(data []byte) map[int]bool {
	if !bytes.Contains(data, []byte(`"Password"`)) {
		return nil
	}
	typed := map[string]bool{}
	values := map[string][]int{}
	var set *rules.Set
	_, _ = set.Scan(data, false, nil, func(l rules.Leaf) error {
		n := len(l.Names)
		if l.Name || l.Number || n == 0 || l.Index[n-1] {
			return nil
		}
		switch l.Names[n-1] {
		case "Type":
			if rules.Unquote(data[l.Start:l.End]) == "Password" {
				typed[strings.Join(l.Names[:n-1], "\x00")] = true
			}
		case "CurrentValue", "DefaultValue":
			k := strings.Join(l.Names[:n-1], "\x00")
			values[k] = append(values[k], l.Start)
		}
		return nil
	})
	out := map[int]bool{}
	for k, at := range values {
		if typed[k] {
			for _, a := range at {
				out[a] = true
			}
		}
	}
	return out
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

// addCred records a credential finding of a value of n bytes held under the member name, which a waiver must give
// to waive it, with the length.
func (s *scanner) addCred(w where, name string, n int, note string) error {
	from := len(s.raw)
	if err := s.add(w.file, w.path, w.index, 0, n, credMatcher, kindScan, note); err != nil {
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
func (s *scanner) spend(n int) bool {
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
// Id and by where it is served, with every attribute's type. Everything kept is charged as it is read. A body that does
// not read whole gives none, but a Bios body is noted as one.
func (s *scanner) attributes(typ, file, url string, data []byte) {
	if typ != "Bios" && typ != "MessageRegistryFile" && typ != "AttributeRegistry" {
		return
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
		if !seen || was == "Enumeration" {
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
				cur.typ = rules.Unquote(data[l.Start:l.End])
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

// copiesOf are the registries a Bios body names: every copy of that Id the capture holds, else every one the
// registry files locate for the name, each copy of each. There are none for a body that names none the capture
// holds, nor for a name located where no registry is.
func (s *scanner) copiesOf(file string) []int {
	name := s.attrFiles[file]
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
func (s *scanner) unlisted(file, name, v string) string {
	if s.attrOver {
		return "registry bound passed"
	}
	copies := s.copiesOf(file)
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
