// SPDX-License-Identifier: BSD-3-Clause

// Package tagdump renders the formats a package decodes as text, for a golden file a test holds the package to. Only
// tests import it.
package tagdump

import (
	"encoding"
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Root is a file the package reads: its path pattern, its kind, the reader that decodes it (yaml or json) and the Go
// type it is decoded into. A root with no kind holds a type that is only decoded from the free nodes of another.
type Root struct {
	File, Kind, Reader string
	Type               reflect.Type
}

// Layout is what Dump renders.
type Layout struct {
	Roots  []Root
	Custom map[reflect.Type]string // accepted forms of a type with its own unmarshaler
	Nodes  map[string]string       // "pkg.T.key": what a yaml.Node or any field holds
	Words  map[string][]string     // a label naming the check site: the closed words checked there
}

const header = `# The formats this package reads: each file, the keys of the types it decodes into, the forms of the types that
# decode themselves, the free nodes, and the closed word lists its checks hold. A test holds it to the code.
# Rewrite it with: go test -tags testhooks -run '^TestRoostSchema$' -update
`

var (
	yamlUnmarshalers = []reflect.Type{reflect.TypeFor[yaml.Unmarshaler](), reflect.TypeFor[encoding.TextUnmarshaler](),
		reflect.TypeFor[interface{ UnmarshalYAML(func(any) error) error }]()}
	jsonUnmarshalers = []reflect.Type{reflect.TypeFor[encoding.TextUnmarshaler](), reflect.TypeFor[jsonv1.Unmarshaler](),
		reflect.TypeFor[json.UnmarshalerFrom]()}
	yamlNode = reflect.TypeFor[yaml.Node]()
	imports  = regexp.MustCompile(`[A-Za-z0-9_.-]+/`)
)

// options are the flag options each reader's tags may carry besides inline: anything else could change what is read.
var options = map[string][]string{"yaml": {"omitempty", "flow"}, "json": {"omitempty", "omitzero"}}

type key struct{ name, typ, flags string }

type walker struct {
	layout Layout
	reader map[reflect.Type]string
	named  map[string]reflect.Type
	blocks map[string][]key
	custom map[reflect.Type]bool
	nodes  map[string]bool
}

// Dump renders s, or fails on a type it cannot render, or a registered row no root reaches.
func Dump(s Layout) ([]byte, error) {
	w := &walker{layout: s, reader: map[reflect.Type]string{}, named: map[string]reflect.Type{}, blocks: map[string][]key{},
		custom: map[reflect.Type]bool{}, nodes: map[string]bool{}}
	var files []string
	for _, r := range s.Roots {
		if r.Reader != "yaml" && r.Reader != "json" {
			return nil, fmt.Errorf("tagdump: %s: the reader %q is neither yaml nor json", r.File, r.Reader)
		}
		if r.Type.Kind() != reflect.Struct {
			return nil, fmt.Errorf("tagdump: %s: the root %s is no struct", r.File, r.Type)
		}
		name, err := w.walk(r.Type, "", r.Reader)
		if err != nil {
			return nil, err
		}
		kind := r.Kind
		if kind == "" {
			kind = "-"
		}
		files = append(files, fmt.Sprintf("file %s kind %s reader %s type %s", r.File, kind, r.Reader, name))
	}
	for t := range s.Custom {
		if !w.custom[t] {
			return nil, fmt.Errorf("tagdump: the custom row for %s is reached by no root", t)
		}
	}
	for k := range s.Nodes {
		if !w.nodes[k] {
			return nil, fmt.Errorf("tagdump: the node row for %s is reached by no root", k)
		}
	}
	paras := [][]string{slices.Sorted(slices.Values(files))}
	for _, name := range slices.Sorted(maps.Keys(w.blocks)) {
		keys := w.blocks[name]
		slices.SortFunc(keys, func(a, b key) int { return strings.Compare(a.name, b.name) })
		para := []string{"type " + name}
		for _, k := range keys {
			para = append(para, "  "+k.name+" "+k.typ+k.flags)
		}
		paras = append(paras, para)
	}
	var custom, nodes, words []string
	for t, forms := range s.Custom {
		custom = append(custom, "custom "+short(t)+": "+forms)
	}
	for k, what := range s.Nodes {
		nodes = append(nodes, "node "+k+": "+what)
	}
	for label, ws := range s.Words {
		words = append(words, "words "+label+": "+strings.Join(sorted(ws), " "))
	}
	for _, rows := range [][]string{custom, nodes, words} {
		paras = append(paras, slices.Sorted(slices.Values(rows)))
	}
	out := header
	for _, para := range paras {
		if len(para) > 0 {
			out += "\n" + strings.Join(para, "\n") + "\n"
		}
	}
	return []byte(out), nil
}

func sorted(words []string) []string {
	out := slices.Sorted(slices.Values(words))
	for i, w := range out {
		if w == "" {
			out[i] = `""`
		}
	}
	return out
}

// short is t's name with the package's name, not its path, before it, at every level of a generic's arguments.
func short(t reflect.Type) string { return imports.ReplaceAllString(t.String(), "") }

// selfDecoding fails on a type that decodes itself and has no custom row: its fields are not what the reader takes.
func (w *walker) selfDecoding(t reflect.Type, at, reader string) error {
	if _, ok := w.layout.Custom[t]; ok {
		w.custom[t] = true
		return nil
	}
	if t.Name() != "" && w.unmarshaler(t, reader) {
		return fmt.Errorf("tagdump: %s: %s decodes itself and has no custom row", at, short(t))
	}
	return nil
}

// keyed says whether a struct has a field that carries the reader's tag.
func keyed(t reflect.Type, reader string) bool {
	if t.Kind() != reflect.Struct {
		return false
	}
	for i := range t.NumField() {
		if _, ok := t.Field(i).Tag.Lookup(reader); ok {
			return true
		}
	}
	return false
}

func (w *walker) unmarshaler(t reflect.Type, reader string) bool {
	ifaces := yamlUnmarshalers
	if reader == "json" {
		ifaces = jsonUnmarshalers
	}
	p := reflect.PointerTo(t)
	return slices.ContainsFunc(ifaces, func(i reflect.Type) bool { return p.Implements(i) })
}

// walk records the block of the struct t under the name it is called by, or owner when it has none, and returns the name.
func (w *walker) walk(t reflect.Type, owner, reader string) (string, error) {
	name := owner
	if t.Name() != "" {
		name = short(t)
	}
	if was, ok := w.reader[t]; ok {
		if was != reader {
			return "", fmt.Errorf("tagdump: %s is reached under both the yaml and the json reader", name)
		}
		return name, nil
	}
	if other, ok := w.named[name]; ok && other != t {
		return "", fmt.Errorf("tagdump: two types are both called %s", name)
	}
	if err := w.selfDecoding(t, name, reader); err != nil {
		return "", err
	}
	w.reader[t], w.named[name] = reader, t
	keys, err := w.keys(t, name, reader, false)
	if err != nil {
		return "", err
	}
	w.blocks[name] = keys
	return name, nil
}

// keys are the keys the reader of t takes, those of an inline struct among them.
func (w *walker) keys(t reflect.Type, name, reader string, inline bool) ([]key, error) {
	var out []key
	for i := range t.NumField() {
		f := t.Field(i)
		in, err := w.field(f, name, reader)
		if err != nil || in.skip {
			if err != nil {
				return nil, err
			}
			continue
		}
		if in.embed {
			ft := f.Type
			if reader == "json" && ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() != reflect.Struct {
				return nil, fmt.Errorf("tagdump: %s.%s: only a struct is inlined, not a map, which takes any key", name, f.Name)
			}
			if err := w.selfDecoding(ft, name+"."+f.Name, reader); err != nil {
				return nil, err
			}
			nested, err := w.keys(ft, name, reader, true)
			if err != nil {
				return nil, err
			}
			out = append(out, nested...)
			continue
		}
		typ, err := w.render(f.Type, name+"."+in.name, reader)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(out, func(o key) bool { return o.name == in.name }) {
			return nil, fmt.Errorf("tagdump: %s.%s: the key %s is taken twice", name, f.Name, in.name)
		}
		if inline {
			in.flags = append([]string{"inline"}, in.flags...)
		}
		out = append(out, key{in.name, typ, strings.Join(append([]string{""}, in.flags...), " ")})
	}
	return out, nil
}

// tagged is what a reader makes of one field: its key and the flags its tag sets, whether it ignores the field, and
// whether the keys of the field's struct are the parent's.
type tagged struct {
	name  string
	flags []string
	skip  bool
	embed bool
}

func (w *walker) field(f reflect.StructField, owner, reader string) (tagged, error) {
	tag := f.Tag.Get(reader)
	if tag == "-" || f.PkgPath != "" && !f.Anonymous {
		return tagged{skip: true}, nil
	}
	parts := strings.Split(tag, ",")
	in := tagged{name: parts[0]}
	for _, o := range parts[1:] {
		switch {
		case o == "inline":
			in.embed = true
		case o == "unknown" && reader == "json":
			return tagged{}, fmt.Errorf("tagdump: %s.%s: the member takes any key", owner, f.Name)
		case slices.Contains(options[reader], o):
			in.flags = append(in.flags, o)
		default:
			return tagged{}, fmt.Errorf("tagdump: %s.%s: the %s option %q is not one it renders", owner, f.Name, reader, o)
		}
	}
	if reader == "json" && f.Anonymous && in.name == "" {
		in.embed = true
	}
	if in.name == "" {
		in.name = f.Name
		if reader == "yaml" {
			in.name = strings.ToLower(in.name)
		}
	}
	return in, nil
}

// render is the name of t as a field's type, walking the structs it holds.
func (w *walker) render(t reflect.Type, at, reader string) (string, error) {
	if _, ok := w.layout.Custom[t]; ok {
		w.custom[t] = true
		if !keyed(t, reader) {
			return short(t), nil
		}
		// A type that decodes itself but carries its reader's tags hands a mapping back to the reader, which takes those
		// keys as it takes any struct's.
		return w.walk(t, at, reader)
	}
	if err := w.selfDecoding(t, at, reader); err != nil {
		return "", err
	}
	if t == yamlNode || t.Kind() == reflect.Interface && t.NumMethod() == 0 {
		if _, ok := w.layout.Nodes[at]; !ok {
			return "", fmt.Errorf("tagdump: %s: a free node with no node row", at)
		}
		w.nodes[at] = true
		return map[bool]string{true: "yaml.Node", false: "any"}[t == yamlNode], nil
	}
	switch t.Kind() {
	case reflect.Pointer:
		in, err := w.render(t.Elem(), at, reader)
		return "*" + in, err
	case reflect.Slice:
		in, err := w.render(t.Elem(), at, reader)
		return "[]" + in, err
	case reflect.Array:
		in, err := w.render(t.Elem(), at, reader)
		return "[" + strconv.Itoa(t.Len()) + "]" + in, err
	case reflect.Map:
		k, err := w.render(t.Key(), at, reader)
		if err != nil {
			return "", err
		}
		in, err := w.render(t.Elem(), at, reader)
		return "map[" + k + "]" + in, err
	case reflect.Struct:
		return w.walk(t, at, reader)
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8,
		reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64, reflect.String:
		if t.PkgPath() != "" {
			return short(t), nil
		}
		return t.Kind().String(), nil
	}
	return "", fmt.Errorf("tagdump: %s: a %s is no kind of a format", at, t.Kind())
}

// Kinds is the kinds the Go sources name, by file name and text: the literal kind argument of the decoding calls, and
// the kind column of the tables of files.
func Kinds(files map[string]string) ([]string, error) {
	seen := map[string]bool{}
	fset := token.NewFileSet()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f, err := parser.ParseFile(fset, name, files[name], 0)
		if err != nil {
			return nil, err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				at := 1
				switch callee(n) {
				case "yamlread.Header":
					at = 2
				case "header", "decode", "decodeJSON", "document":
				default:
					return true
				}
				if len(n.Args) > at {
					if s, ok := literal(n.Args[at]); ok {
						seen[s] = true
					}
				}
			case *ast.CompositeLit:
				if len(n.Elts) < 2 {
					return true
				}
				file, ok1 := literal(n.Elts[0])
				kind, ok2 := literal(n.Elts[1])
				if ok1 && ok2 && (strings.HasSuffix(file, ".yaml") || strings.HasSuffix(file, ".json")) {
					seen[kind] = true
				}
			}
			return true
		})
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

// callee is the name a call is made by: its function, with the package before it of a package's function, and no
// receiver before a method's.
func callee(c *ast.CallExpr) string {
	switch f := c.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		if id, ok := f.X.(*ast.Ident); ok && id.Name == "yamlread" {
			return "yamlread." + f.Sel.Name
		}
		return f.Sel.Name
	}
	return ""
}

func literal(e ast.Expr) (string, bool) {
	l, ok := e.(*ast.BasicLit)
	if !ok || l.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(l.Value)
	return s, err == nil
}

// KindsIn is Kinds of the Go files of dir that are not tests.
func KindsIn(dir string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(paths) == 0 {
		return nil, errors.Join(err, fmt.Errorf("tagdump: no Go files in %s", dir))
	}
	files := map[string]string{}
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		files[p] = string(data)
	}
	return Kinds(files)
}

// Golden holds got to the file at path, or writes the file when update is set. A difference or a missing file is an
// error in fixed words.
func Golden(path string, got []byte, update bool) error {
	if update {
		return os.WriteFile(path, got, 0o600)
	}
	want, err := os.ReadFile(path)
	if err != nil || string(want) != string(got) {
		return fmt.Errorf("the roost schema differs from %s: if the change is meant, rerun with -update and commit the file",
			path)
	}
	return nil
}
