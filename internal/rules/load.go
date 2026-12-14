// SPDX-License-Identifier: BSD-3-Clause

package rules

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/yamlread"
)

//go:embed files/*.yaml
var embedded embed.FS

// Bounds on a rule file and on the set of them.
const (
	// MaxFile is the most bytes a rule file holds.
	MaxFile         = 256 << 10
	maxNodes        = 16 << 10
	maxWidth        = 2 << 10
	maxDepth        = 6
	maxNamed        = 16
	maxRules        = 4 << 10
	maxSuffixes     = 512
	maxProperty     = 128
	maxType         = 64
	maxHeaders      = 64
	maxHeader       = 64
	maxMembers      = 64
	maxPrefix       = 32
	maxPlaceholders = 256
	maxPlaceholder  = 64
	maxParts        = 64
	maxPattern      = 512
	maxProg         = 2000
)

// Action is what a rule does where its property is found.
type Action string

// The actions: a replace rule collects what its property holds, in its class; the others keep it, keep and list it,
// or take it for a word.
const (
	ActionReplace    Action = "replace"
	ActionKeep       Action = "keep"
	ActionReview     Action = "review"
	ActionVocabulary Action = "vocabulary"
)

// Source is where a rule file comes from, which sets what it may hold.
type Source int

// A rule file the binary ships may hold every rule; one from a roost may only replace, so it can only make a run
// stricter.
const (
	Bundled Source = iota
	Roost
)

// The kinds of refusal beyond those of yamlread. A refusal names the file and one kind, and quotes nothing it holds.
var (
	ErrName     = errors.New("rules: a rule file's name is refused")
	ErrAction   = errors.New("has a rule with an action that is missing or not allowed")
	ErrClass    = errors.New("has a rule with a class that is missing or not allowed")
	ErrOption   = errors.New("has a rule with an option its action or class does not take")
	ErrValue    = errors.New("has a value that is not allowed")
	ErrBound    = errors.New("is over a limit")
	ErrPattern  = errors.New("has a part whose pattern is no expression of exactly one group")
	ErrDead     = errors.New("has a rule an earlier file makes dead")
	ErrConflict = errors.New("has two rules of one key that differ")
)

type ruleDoc struct {
	Property string   `yaml:"property"`
	Type     string   `yaml:"type"`
	Suffix   bool     `yaml:"suffix"`
	Action   string   `yaml:"action"`
	Class    string   `yaml:"class"`
	Prefix   string   `yaml:"prefix"`
	Domain   bool     `yaml:"domain"`
	Image    bool     `yaml:"image"`
	Members  []string `yaml:"members"`
}

// RoostPart is a part of a rule file: the names a pattern finds inside a string.
type RoostPart struct {
	Type     string `yaml:"type"`
	Property string `yaml:"property"`
	Pattern  string `yaml:"pattern"`
}

type fileDoc struct {
	APIVersion        string      `yaml:"apiVersion"`
	Kind              string      `yaml:"kind"`
	Revision          int         `yaml:"revision"`
	Properties        []ruleDoc   `yaml:"properties"`
	Parts             []RoostPart `yaml:"parts"`
	Placeholders      []string    `yaml:"placeholders"`
	CredentialHeaders []string    `yaml:"credentialHeaders"`
}

// RoostRule is a rule of a roost's file, which holds no field that keeps an original's bytes or skips a value.
type RoostRule struct {
	Property string `yaml:"property"`
	Type     string `yaml:"type"`
	Suffix   bool   `yaml:"suffix"`
	Action   string `yaml:"action"`
	Class    string `yaml:"class"`
	Domain   bool   `yaml:"domain"`
	Image    bool   `yaml:"image"`
}

// RoostFile is the document of a roost's rule file, as the roost's schema reference lists it.
type RoostFile struct {
	APIVersion        string      `yaml:"apiVersion"`
	Kind              string      `yaml:"kind"`
	Revision          int         `yaml:"revision"`
	Properties        []RoostRule `yaml:"properties"`
	Parts             []RoostPart `yaml:"parts"`
	CredentialHeaders []string    `yaml:"credentialHeaders"`
}

func reader() *yamlread.Reader {
	return yamlread.New(yamlread.Limits{Bytes: MaxFile, Files: 1, Total: MaxFile, Nodes: maxNodes, Width: maxWidth,
		Depth: maxDepth, KeyWork: 2 * maxWidth * maxWidth})
}

// ValidName says whether name is one a rule file may have: lower case letters and digits, hyphens and underscores,
// of 1 to 64 bytes, not starting with a hyphen or an underscore.
func ValidName(name string) bool {
	if name == "" || len(name) > 64 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
		return false
	}
	return name[0] != '-' && name[0] != '_'
}

// Embedded is the rule file shipped in the binary under name.
func Embedded(name string) (File, error) {
	if !ValidName(name) {
		return File{}, ErrName
	}
	data, err := embedded.ReadFile("files/" + name + ".yaml")
	if err != nil {
		if data, err = testFile(name); err != nil {
			return File{}, fmt.Errorf("rules: file %s %w", name, yamlread.ErrMissing)
		}
	}
	return Parse(name, data, Bundled)
}

// Read is the rule file name in a roost's sanitizer directory, read as a roost's.
func Read(fsys fs.FS, name string) (File, error) {
	if !ValidName(name) {
		return File{}, ErrName
	}
	data, err := reader().File(fsys, name+".yaml")
	if err != nil {
		return File{}, fmt.Errorf("rules: file %s %w", name, err)
	}
	return Parse(name, data, Roost)
}

// Parse reads the rule file name from its bytes, refusing what a file from src may not hold.
func Parse(name string, data []byte, src Source) (File, error) {
	if !ValidName(name) {
		return File{}, ErrName
	}
	f, err := parse(name, data, src)
	if err != nil {
		return File{}, fmt.Errorf("rules: file %s %w", name, err)
	}
	return f, nil
}

func parse(name string, data []byte, src Source) (File, error) {
	doc, err := reader().Parse(data)
	if err != nil {
		return File{}, err
	}
	if err := yamlread.Header(doc, yamlread.APIVersion, "SanitizerRules"); err != nil {
		return File{}, err
	}
	var d fileDoc
	if src == Roost {
		var rd RoostFile
		if err := yamlread.DecodeText(data, &rd); err != nil {
			return File{}, err
		}
		d = fileDoc{Revision: rd.Revision, CredentialHeaders: rd.CredentialHeaders, Parts: rd.Parts}
		for _, r := range rd.Properties {
			d.Properties = append(d.Properties, ruleDoc{Property: r.Property, Type: r.Type, Suffix: r.Suffix,
				Action: r.Action, Class: r.Class, Domain: r.Domain, Image: r.Image})
		}
	} else if err := yamlread.DecodeText(data, &d); err != nil {
		return File{}, err
	}
	if d.Revision < 1 {
		return File{}, ErrValue
	}
	h := sha256.Sum256(data)
	f := File{Name: name, Version: d.Revision, Placeholders: d.Placeholders, CredentialHeaders: d.CredentialHeaders,
		sum: hex.EncodeToString(h[:])}
	for _, r := range d.Properties {
		rule, err := ruleOf(r, src)
		if err != nil {
			return File{}, err
		}
		f.Properties = append(f.Properties, rule)
	}
	if f.parts, err = partsOf(d.Parts); err != nil {
		return File{}, err
	}
	return f, checkLists(f)
}

func ruleOf(d ruleDoc, src Source) (Rule, error) {
	if err := checkName(d.Property, maxProperty, printable); err != nil {
		return Rule{}, err
	}
	if d.Type != "" {
		if err := checkName(d.Type, maxType, alnum); err != nil {
			return Rule{}, err
		}
	}
	r := Rule{Property: d.Property, Type: d.Type, Action: Action(d.Action), Class: d.Class, Prefix: d.Prefix,
		Domain: d.Domain, Suffix: d.Suffix, Image: d.Image, Members: d.Members}
	switch r.Action {
	case ActionReplace:
		c, err := identity.Parse(r.Class)
		if err != nil || c == identity.Freetext || src == Roost && c == identity.Timestamp {
			return Rule{}, ErrClass
		}
	case ActionKeep, ActionReview, ActionVocabulary:
		if src == Roost {
			return Rule{}, ErrAction
		}
		if r.Class != "" {
			return Rule{}, ErrClass
		}
	default:
		return Rule{}, ErrAction
	}
	if len(r.Prefix) > maxPrefix {
		return Rule{}, ErrBound
	}
	if r.Prefix != "" && r.Class != string(identity.Serial) ||
		(r.Domain || r.Image) && r.Class != string(identity.Name) ||
		r.Members != nil && r.Action != ActionKeep {
		return Rule{}, ErrOption
	}
	if r.Members != nil {
		if len(r.Members) > maxMembers {
			return Rule{}, ErrBound
		}
		if len(r.Members) == 0 {
			return Rule{}, ErrValue
		}
		for _, m := range r.Members {
			if err := checkName(m, maxProperty, printable); err != nil {
				return Rule{}, err
			}
		}
	}
	return r, nil
}

// partsOf compiles a file's parts, refusing one that names no type, a property or pattern it may not, or a pattern
// that is no expression with one group.
func partsOf(docs []RoostPart) ([]part, error) {
	if len(docs) > maxParts {
		return nil, ErrBound
	}
	var out []part
	for _, d := range docs {
		if err := checkName(d.Type, maxType, alnum); err != nil {
			return nil, err
		}
		if d.Property != "" {
			if err := checkName(d.Property, maxProperty, printable); err != nil {
				return nil, err
			}
		}
		if len(d.Pattern) > maxPattern {
			return nil, ErrBound
		}
		re, err := regexp.Compile(d.Pattern)
		if err != nil || re.NumSubexp() != 1 {
			return nil, ErrPattern
		}
		if tooBig(d.Pattern) {
			return nil, ErrBound
		}
		out = append(out, part{typ: d.Type, member: d.Property, re: re})
	}
	return out, nil
}

// tooBig says whether a pattern, already known to compile, compiles to a program of over maxProg instructions: the
// cost of a match is that times the string.
func tooBig(pattern string) bool {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return true
	}
	prog, err := syntax.Compile(re.Simplify())
	return err != nil || len(prog.Inst) > maxProg
}

func printable(c rune) bool { return c > ' ' && c < 0x7f }

func alnum(c rune) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func checkName(v string, most int, ok func(rune) bool) error {
	switch {
	case v == "":
		return ErrValue
	case len(v) > most:
		return ErrBound
	case strings.ContainsFunc(v, func(c rune) bool { return !ok(c) }):
		return ErrValue
	}
	return nil
}

// checkLists bounds a file's placeholders and credential headers.
func checkLists(f File) error {
	if len(f.Placeholders) > maxPlaceholders || len(f.CredentialHeaders) > maxHeaders {
		return ErrBound
	}
	for _, p := range f.Placeholders {
		if p == "" {
			return ErrValue
		}
		if len(p) > maxPlaceholder {
			return ErrBound
		}
	}
	for _, h := range f.CredentialHeaders {
		if err := checkName(h, maxHeader, func(c rune) bool { return alnum(c) || c == '-' || c == '_' }); err != nil {
			return err
		}
	}
	return nil
}

// key is what a rule is for: its property, case aside, its type and whether it is a suffix.
type key struct {
	property, typ string
	suffix        bool
}

func keyOf(r Rule) key { return key{strings.ToLower(r.Property), r.Type, r.Suffix} }

// sameRule says whether two rules do the same.
func sameRule(a, b Rule) bool {
	return a.Action == b.Action && a.Class == b.Class && a.Prefix == b.Prefix && a.Domain == b.Domain &&
		a.Image == b.Image && slices.Equal(a.Members, b.Members)
}

// check refuses the files whose rules cannot all take effect, or are too many. A rule base already gives otherwise is
// not refused: its file is among the names it returns.
func check(files []File) (covered []string, err error) {
	if len(files) > maxNamed+1 {
		return nil, fmt.Errorf("rules: file %s %w", files[maxNamed+1].Name, ErrBound)
	}
	total, suffixes := 0, 0
	type held struct {
		Rule
		file string
	}
	earlier := map[key][]held{}
	for _, f := range files {
		own := map[key]Rule{}
		for _, r := range f.Properties {
			if total++; total > maxRules {
				return nil, fmt.Errorf("rules: file %s %w", f.Name, ErrBound)
			}
			if suffixes += btoi(r.Suffix); suffixes > maxSuffixes {
				return nil, fmt.Errorf("rules: file %s %w", f.Name, ErrBound)
			}
			k := keyOf(r)
			if o, ok := own[k]; ok && !sameRule(o, r) {
				return nil, fmt.Errorf("rules: file %s %w", f.Name, ErrConflict)
			}
			own[k] = r
			if !r.identifier() {
				continue
			}
			for _, e := range earlier[key{k.property, "", k.suffix}] {
				if (e.Type == "" || e.Type == r.Type) && !sameRule(e.Rule, r) {
					if e.file != "base" {
						return nil, fmt.Errorf("rules: file %s %w", f.Name, ErrDead)
					}
					covered = append(covered, f.Name)
				}
			}
		}
		for _, r := range f.Properties {
			if r.identifier() {
				k := keyOf(r)
				earlier[key{k.property, "", k.suffix}] = append(earlier[key{k.property, "", k.suffix}], held{r, f.Name})
			}
		}
	}
	type shape struct{ typ, member, pattern string }
	given := map[shape]bool{}
	for _, f := range files {
		for _, p := range f.parts {
			s := shape{p.typ, strings.ToLower(p.member), p.re.String()}
			if f.Name != "base" && given[s] {
				covered = append(covered, f.Name)
			}
			given[s] = given[s] || f.Name == "base"
		}
	}
	slices.Sort(covered)
	return slices.Compact(covered), nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
