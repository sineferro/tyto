// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"encoding"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/yamlread"
)

// id is a name the tree's paths are built from: a controller, level or bundle.
var id = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// reader reads the tree within its limits. No error it returns quotes what it read.
type reader struct {
	fsys fs.FS
	y    *yamlread.Reader
}

// maxDepth is the deepest a node of the tree lies below its document.
const maxDepth = 64

func (r *reader) bounded() *yamlread.Reader {
	if r.y == nil {
		r.y = yamlread.New(yamlread.Limits{Bytes: maxFile, Files: maxFiles, Total: maxTotal, Nodes: maxNodes,
			Width: maxWidth, Depth: maxDepth, KeyWork: KeyWork()})
	}
	return r.y
}

// Reader reads files of a tree within the limits Load reads a tree in, each parsed by Parse.
func Reader() *yamlread.Reader { return (&reader{}).bounded() }

// Parse parses data, one file of a tree read by y, a Reader: its nodes bounded before it is parsed, by a file's bound and
// by what is left of y's, then counted with the rest of y's.
func Parse(y *yamlread.Reader, data []byte) (*yaml.Node, error) {
	l := y.Limits
	l.Nodes, l.KeyWork = min(maxFileNodes, y.NodesLeft()), KeyWork()
	doc, err := yamlread.New(l).Parse(data)
	if err != nil {
		return nil, err
	}
	return doc, y.Walk(doc)
}

// file reads one file; ok is false when it does not exist.
func (r *reader) file(name string) (data []byte, ok bool, err error) {
	data, err = r.bounded().File(r.fsys, name)
	if errors.Is(err, yamlread.ErrMissing) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("platform: %s %w", name, said(err))
	}
	return data, true, nil
}

// said is a reader's refusal in the tree's words.
func said(err error) error {
	w, ok := words[err]
	if !ok {
		return ErrMalformed
	}
	if w.says == "" {
		return w.is
	}
	return fmt.Errorf("%w: %s", w.is, w.says)
}

var words = map[error]struct {
	is   error
	says string
}{
	yamlread.ErrRead:       {ErrRead, ""},
	yamlread.ErrNotRegular: {ErrMalformed, "not a regular file"},
	yamlread.ErrBytes:      {ErrTooLarge, ""},
	yamlread.ErrFiles:      {ErrTooLarge, "too many files"},
	yamlread.ErrTotal:      {ErrTooLarge, "the tree is too large"},
	yamlread.ErrDocuments:  {ErrMalformed, "more than one document"},
	yamlread.ErrNodes:      {ErrTooLarge, "too many nodes"},
	yamlread.ErrWidth:      {ErrTooLarge, "a mapping or sequence too wide"},
	yamlread.ErrKeyWork:    {ErrTooLarge, "a mapping or sequence too wide"},
	yamlread.ErrDepth:      {ErrTooLarge, "nested too deep"},
	yamlread.ErrAnchor:     {ErrMalformed, "an anchor"},
	yamlread.ErrAlias:      {ErrMalformed, "an alias"},
	yamlread.ErrMerge:      {ErrMalformed, "a merge key"},
	yamlread.ErrTag:        {ErrMalformed, "a tag outside the core schema"},
	yamlread.ErrDuplicate:  {ErrMalformed, "a key twice"},
	yamlread.ErrVersion:    {ErrVersion, ""},
	yamlread.ErrKind:       {ErrVersion, ""},
}

// decode reads name into v, a document of kind; a missing file is an error unless optional, and leaves v alone.
func (r *reader) decode(name, kind string, v any, optional bool) error {
	data, ok, err := r.file(name)
	if err != nil {
		return err
	}
	if !ok {
		if optional {
			return nil
		}
		return fmt.Errorf("platform: %s %w", name, ErrMissing)
	}
	doc, err := r.parse(name, data)
	if err != nil {
		return err
	}
	return decodeNode(name, kind, doc, data, v)
}

// parse reads exactly one YAML document as a node tree, counting it against the tree's limits.
func (r *reader) parse(name string, data []byte) (*yaml.Node, error) {
	doc, err := Parse(r.bounded(), data)
	if err != nil {
		return nil, fmt.Errorf("platform: %s %w", name, said(err))
	}
	return doc, nil
}

// walk counts a tree built from parsed ones against the same limits.
func (r *reader) walk(name string, doc *yaml.Node) error {
	if err := r.bounded().Walk(doc); err != nil {
		return fmt.Errorf("platform: %s %w", name, said(err))
	}
	return nil
}

// header refuses a document that is not of kind at this version.
func header(name, kind string, doc *yaml.Node) error {
	if err := yamlread.Header(doc, yamlread.APIVersion, kind); err != nil {
		return fmt.Errorf("platform: %s %w", name, said(err))
	}
	return nil
}

func decodeNode(name, kind string, doc *yaml.Node, data []byte, v any) error {
	if err := header(name, kind, doc); err != nil {
		return err
	}
	if kind == "ControllerSet" && nulled(doc) {
		return fmt.Errorf("platform: %s %w: a capability named by a null", name, ErrMalformed)
	}
	if kind == "ControllerSet" && nulledIPMI(doc) {
		return fmt.Errorf("platform: %s %w: /ipmi: a null, which would read as left out", name, ErrMalformed)
	}
	if stated := below(doc, "ipmi"); kind == "ControllerSet" && stated != nil {
		if err := yamlread.Numbers(reflect.TypeFor[IPMI](), stated, "/ipmi"); err != nil {
			return fmt.Errorf("platform: %s %w: %w", name, ErrMalformed, err)
		}
	}
	if kind == "ControllerSet" {
		for _, c := range []struct {
			at string
			t  reflect.Type
		}{
			{"/capabilities/event-log", reflect.TypeFor[EventLog]()},
			{"/capabilities/surface-life/ipmi", reflect.TypeFor[Surface]()},
		} {
			if stated := below(doc, strings.Split(c.at[1:], "/")...); stated != nil {
				if err := yamlread.Numbers(c.t, stated, c.at); err != nil {
					return fmt.Errorf("platform: %s %w: %w", name, ErrMalformed, err)
				}
			}
		}
	}
	if kind == "FirmwareSteps" && unwritten(doc, "refusal") {
		return fmt.Errorf("platform: %s %w: a refusal written null or empty", name, ErrMalformed)
	}
	if kind == "FirmwareSteps" && nullStep(doc) {
		return fmt.Errorf("platform: %s %w: a list or a bundle in one written null", name, ErrMalformed)
	}
	if kind == "Hardware" && emptied(doc) {
		return fmt.Errorf("platform: %s %w: a value written empty where leaving it out is the default", name, ErrMalformed)
	}
	if err := yamlread.DecodeText(data, v); err != nil {
		if kind == "Emulation" {
			if at, why := emulationFault(doc); at != "" {
				return fmt.Errorf("platform: %s %w: %s: %w", name, ErrMalformed, at, why)
			}
		}
		if stated := below(doc, "ipmi"); kind == "ControllerSet" && stated != nil && errors.Is(err, yamlread.ErrType) {
			if at, why := misplaced(reflect.TypeFor[IPMI](), stated, "/ipmi"); at != "" {
				return fmt.Errorf("platform: %s %w: %s: %w", name, ErrMalformed, at, why)
			}
		}
		return fmt.Errorf("platform: %s %w", name, said(err))
	}
	if set, ok := v.(*ControllerSet); ok {
		set.IPMI.thresholdsStated(doc)
	}
	if e, ok := v.(*Emulation); ok {
		e.defaultReady(doc)
		e.lineOrder(doc)
	}
	return nil
}

var (
	selfRead = reflect.TypeFor[yaml.Unmarshaler]()
	textRead = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// misplaced finds the first place under at where the node n is not what a t reads, and the fixed words for why. It reads only
// to find that place, after the decoder has refused the file as a whole without saying where; a key of a map is the file's
// own, and is left out of the place, as yamlread.Numbers leaves it.
func misplaced(t reflect.Type, n *yaml.Node, at string) (string, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	p := reflect.PointerTo(t)
	if !p.Implements(selfRead) && !p.Implements(textRead) {
		switch {
		case t.Kind() == reflect.Slice && n.Kind == yaml.SequenceNode:
			for i, c := range n.Content {
				if where, why := misplaced(t.Elem(), c, at+"/"+strconv.Itoa(i)); where != "" {
					return where, why
				}
			}
			return "", nil
		case t.Kind() == reflect.Map && n.Kind == yaml.MappingNode:
			for i := 1; i < len(n.Content); i += 2 {
				if where, why := misplaced(t.Elem(), n.Content[i], at); where != "" {
					return where, why
				}
			}
			return "", nil
		case t.Kind() == reflect.Struct && n.Kind == yaml.MappingNode:
			for i := range t.NumField() {
				f := t.Field(i)
				key, options, _ := strings.Cut(f.Tag.Get("yaml"), ",")
				if options == "inline" {
					if where, why := misplaced(f.Type, n, at); where != "" {
						return where, why
					}
					continue
				}
				for k := 0; k+1 < len(n.Content); k += 2 {
					if n.Content[k].Value != key {
						continue
					}
					if where, why := misplaced(f.Type, n.Content[k+1], at+"/"+key); where != "" {
						return where, why
					}
				}
			}
			return "", nil
		}
	}
	err := n.Decode(reflect.New(t).Interface())
	switch {
	case err == nil:
		return "", nil
	case errors.Is(err, errLitValue), errors.Is(err, errLANValue):
		return at, err
	}
	return at, yamlread.ErrType
}

// writtenEmpty says whether a mapping has key as an empty string.
func writtenEmpty(item *yaml.Node, key string) bool {
	for j := 0; j+1 < len(item.Content); j += 2 {
		v := item.Content[j+1]
		if item.Content[j].Value == key && v.Kind == yaml.ScalarNode && v.Tag == "!!str" && v.Value == "" {
			return true
		}
	}
	return false
}

// emptied says whether a hardware document writes an empty string for a host's complete, noBoot or consolePort, a
// statechart's parent or a constraint's when, each of which reads as leaving it out. The decoder cannot tell the two
// apart.
func emptied(doc *yaml.Node) bool {
	root := doc
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	empty := func(group *yaml.Node, key string) bool {
		for i := 0; i+1 < len(group.Content); i += 2 {
			if writtenEmpty(group.Content[i+1], key) {
				return true
			}
		}
		return false
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		v := root.Content[i+1]
		switch root.Content[i].Value {
		case "hosts":
			if empty(v, "complete") || empty(v, "noBoot") || empty(v, "consolePort") {
				return true
			}
		case "statechart":
			if empty(v, "parent") {
				return true
			}
		case "power":
			for j := 0; j+1 < len(v.Content); j += 2 {
				if v.Content[j].Value == "constraints" && empty(v.Content[j+1], "when") {
					return true
				}
			}
		}
	}
	return false
}

// nullStep says whether a firmware steps document writes a bundle's list, or a bundle in one, as a null, which would
// read as an empty list or be dropped from it.
func nullStep(doc *yaml.Node) bool {
	root := doc
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "next" {
			continue
		}
		next := root.Content[i+1].Content
		for j := 1; j < len(next); j += 2 {
			isNull := func(n *yaml.Node) bool { return n.Tag == "!!null" }
			if isNull(next[j]) || slices.ContainsFunc(next[j].Content, isNull) {
				return true
			}
		}
	}
	return false
}

// nulled says whether a capabilities document names a capability with a null value, which would read as not named.
func nulled(doc *yaml.Node) bool {
	root := doc
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "capabilities" {
			continue
		}
		caps := root.Content[i+1].Content
		for j := 1; j < len(caps); j += 2 {
			if caps[j].Tag == "!!null" || caps[j-1].Value == "surface-life" && anyNull(caps[j]) ||
				caps[j-1].Value == "firmware-update" && nullLock(caps[j]) {
				return true
			}
		}
	}
	return false
}

// nulledIPMI says whether a set gives its IPMI keys, or one of them, as a null: the first would read as serving none.
func nulledIPMI(doc *yaml.Node) bool {
	root := doc
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "ipmi" && anyNull(root.Content[i+1]) {
			return true
		}
	}
	return false
}

// nullLock says whether a firmware update writes its lock as a null, which would read as no lock.
func nullLock(n *yaml.Node) bool {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == "lock" && n.Content[i+1].Tag == "!!null" {
			return true
		}
	}
	return false
}

// anyNull says whether n or a node below it is a null, which a surface's optional end would read as left out.
func anyNull(n *yaml.Node) bool {
	return n.Tag == "!!null" || slices.ContainsFunc(n.Content, anyNull)
}

// unwritten says whether a document gives key as a null or an empty string, which the decoder reads as leaving it out.
func unwritten(doc *yaml.Node, key string) bool {
	root := doc
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		v := root.Content[i+1]
		if root.Content[i].Value == key && v.Kind == yaml.ScalarNode && (v.Tag == "!!null" || v.Value == "") {
			return true
		}
	}
	return false
}
