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

// refusal is the refusal of file as is, with what of it is refused.
func refusal(file string, is error, what string) error {
	return fmt.Errorf("platform: %s %w: %s", file, is, what)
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
		return refusal(name, ErrMalformed, "a capability named by a null")
	}
	if kind == "ControllerSet" && anyNull(yamlread.Below(doc, "ipmi")) {
		return refusal(name, ErrMalformed, "/ipmi: a null, which would read as left out")
	}
	if err := yamlread.Numbers(reflect.TypeOf(v).Elem(), doc, ""); err != nil {
		return fmt.Errorf("platform: %s %w: %w", name, ErrMalformed, err)
	}
	if kind == "FirmwareSteps" && unwritten(doc, "refusal") {
		return refusal(name, ErrMalformed, "a refusal written null or empty")
	}
	if kind == "FirmwareSteps" && nullStep(doc) {
		return refusal(name, ErrMalformed, "a list or a bundle in one written null")
	}
	if kind == "Hardware" && emptied(doc) {
		return refusal(name, ErrMalformed, "a value written empty where leaving it out is the default")
	}
	if err := yamlread.DecodeText(data, v); err != nil {
		if kind == "Emulation" {
			if at, why := emulationFault(doc); at != "" {
				return fmt.Errorf("platform: %s %w: %s: %w", name, ErrMalformed, at, why)
			}
		}
		if stated := yamlread.Below(doc, "ipmi"); kind == "ControllerSet" && stated != nil && errors.Is(err, yamlread.ErrType) {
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
		var where string
		var why error
		if yamlread.Parts(t, n, at, func(t reflect.Type, n *yaml.Node, at string) bool {
			where, why = misplaced(t, n, at)
			return where == ""
		}) {
			return where, why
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

// emptied says whether a hardware document writes an empty string for a host's complete, noBoot or consolePort, a
// statechart's parent or a constraint's when, each of which reads as leaving it out. The decoder cannot tell the two
// apart.
func emptied(doc *yaml.Node) bool {
	empty := func(group *yaml.Node, keys ...string) bool {
		if group == nil {
			return false
		}
		for _, item := range yamlread.Pairs(group) {
			for _, key := range keys {
				if v := yamlread.Below(item, key); v != nil && v.Kind == yaml.ScalarNode && v.Tag == "!!str" && v.Value == "" {
					return true
				}
			}
		}
		return false
	}
	return empty(yamlread.Below(doc, "hosts"), "complete", "noBoot", "consolePort") ||
		empty(yamlread.Below(doc, "statechart"), "parent") || empty(yamlread.Below(doc, "power", "constraints"), "when")
}

// isNull says whether n is there and is a null.
func isNull(n *yaml.Node) bool { return n != nil && n.Tag == "!!null" }

// nullStep says whether a firmware steps document writes a bundle's list, or a bundle in one, as a null, which would
// read as an empty list or be dropped from it.
func nullStep(doc *yaml.Node) bool {
	next := yamlread.Below(doc, "next")
	if next == nil {
		return false
	}
	for _, list := range yamlread.Pairs(next) {
		if isNull(list) || slices.ContainsFunc(list.Content, isNull) {
			return true
		}
	}
	return false
}

// nulled says whether a capabilities document names a capability with a null value, which would read as not named, or
// writes a surface's optional end or a firmware update's lock as one, which would read as left out.
func nulled(doc *yaml.Node) bool {
	caps := yamlread.Below(doc, "capabilities")
	if caps == nil {
		return false
	}
	for name, v := range yamlread.Pairs(caps) {
		if isNull(v) || name.Value == "surface-life" && anyNull(v) ||
			name.Value == "firmware-update" && isNull(yamlread.Below(v, "lock")) {
			return true
		}
	}
	return false
}

// anyNull says whether n is there and it or a node below it is a null.
func anyNull(n *yaml.Node) bool {
	return isNull(n) || n != nil && slices.ContainsFunc(n.Content, anyNull)
}

// unwritten says whether a document gives key as a null or an empty string, which the decoder reads as leaving it out.
func unwritten(doc *yaml.Node, key string) bool {
	v := yamlread.Below(doc, key)
	return v != nil && v.Kind == yaml.ScalarNode && (isNull(v) || v.Value == "")
}
