// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/roost"
)

var (
	resourcePath = regexp.MustCompile(`^/redfish(/[^/?#]+)*$`)
	hexTag       = regexp.MustCompile(`^(W/)?"?([0-9a-fA-F]{1,64})"?$`)
)

// maxDepth is the deepest a body may nest.
const maxDepth = 56

// maxShort is the longest a header's name or value, or a content type, may be in a machine file.
const maxShort = 256

// machineFile is the machine file of the capture: one style for each controller that answered, drawn from the head of its
// first answer, and each resource as a plain body under its style. The bodies are the capture's as sanitized, which is
// the machine's oracle made of it; what the file does not say, as the answers to what is missing, is left for its
// characteriser.
func machineFile(ctx context.Context, o *opened, req Request) ([]byte, error) {
	styles := Map{}
	var resources List
	have, paths := map[string]bool{}, map[string]bool{}
	raw := 0
	for _, r := range o.store.Resources() {
		c := string(cmp.Or(r.Controller, answerer.BMC))
		at := r.Path
		if at != "/" {
			at = strings.TrimSuffix(at, "/")
		}
		if r.Defect != "" || !resourcePath.MatchString(at) || paths[c+at] {
			continue
		}
		if raw += len(r.Body); raw > maxMachineBytes {
			return nil, ErrBounds
		}
		if err := interrupted(ctx); err != nil {
			return nil, err
		}
		body, ok := decodeBody(r.Body)
		if !ok {
			continue
		}
		paths[c+at] = true
		if !have[c] {
			have[c] = true
			styles = append(styles, Member{c, styleOf(r.Headers)})
		}
		res := Map{{"path", at}, {"style", c}}
		if a := header(r.Headers, "Allow"); a != "" && len(a) <= maxShort {
			res = append(res, Member{"allow", a})
		}
		resources = append(resources, append(res, Member{"body", body}))
	}
	if len(resources) == 0 {
		return nil, ErrBounds
	}
	slices.SortStableFunc(styles, func(a, b Member) int { return strings.Compare(a.Key, b.Key) })
	out := Map{{"apiVersion", "tyto/v1"}, {"kind", "Machine"}, {"family", o.store.Family()}, {"platform", req.Platform},
		{"styles", styles}, {"resources", resources}}
	data := Emit(out)
	if err := o.roost.FitMachine(req.Machine, data); err != nil {
		return nil, machineRefusal(err)
	}
	return data, nil
}

// machineRefusal is err, a refusal of the machine file with the roost's machines, as a scaffold's: a file past its own
// bounds, or the roost's machines past those they share, is the bounds on a scaffold; anything else is the roost's own.
func machineRefusal(err error) error {
	for _, k := range []error{yamlread.ErrBytes, yamlread.ErrTotal, yamlread.ErrFiles, yamlread.ErrNodes, yamlread.ErrWidth,
		yamlread.ErrDepth, yamlread.ErrKeyWork, roost.ErrTooMany} {
		if errors.Is(err, k) {
			return ErrBounds
		}
	}
	return err
}

func header(hs []importer.Header, name string) string {
	for _, h := range hs {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

// styleOf is how the controller whose answer has headers hs writes its answers: its headers in order, those a fill stands
// for as the fill, the ETag as its form, and the rest as written where they are short. Of an answer that gives the ETag
// or the content type twice, the first draws the style, which states each once.
func styleOf(hs []importer.Header) Map {
	var style Map
	var heads List
	var tagged, drawn, typed bool
	for _, h := range hs {
		fill := map[string]string{"content-type": "${type}", "content-length": "${length}", "allow": "${allow}",
			"date": "${date}"}[strings.ToLower(h.Name)]
		switch {
		case strings.EqualFold(h.Name, "ETag") && tagged:
			if !drawn {
				continue
			}
			fill = "${etag}"
		case strings.EqualFold(h.Name, "ETag"):
			tagged = true
			m := hexTag.FindStringSubmatch(h.Value)
			if m == nil || m[1] != "" && !strings.Contains(h.Value, `"`) {
				continue
			}
			etag := Map{{"digits", len(m[2])}}
			if m[2] != strings.ToLower(m[2]) && m[2] == strings.ToUpper(m[2]) {
				etag = append(etag, Member{"upper", true})
			}
			if strings.Contains(h.Value, `"`) {
				etag = append(etag, Member{"quoted", true})
			}
			if m[1] != "" {
				etag = append(etag, Member{"weak", true})
			}
			style = append(style, Member{"etag", etag})
			fill, drawn = "${etag}", true
		case strings.EqualFold(h.Name, "Content-Type"):
			if !typed && len(h.Value) <= maxShort {
				style = append(style, Member{"contentType", h.Value})
			}
			typed = true
		case fill == "" && (len(h.Name) > maxShort || len(h.Value) > maxShort || strings.Contains(h.Value, "${")):
			continue
		}
		heads = append(heads, List{h.Name, cmp.Or(fill, h.Value)})
	}
	return append(style, Member{"headers", heads})
}

// decodeBody is object, which a test counts the calls of.
var decodeBody = object

// object is the JSON object of body as a Map that keeps its members in the order written, and whether it is one. It reads
// the body as strict JSON, as every body is read, so a name given twice or text that is not UTF-8 is no object.
func object(body []byte) (Map, bool) {
	var o ordered
	if redfish.Strict(body, maxMachineBytes, &o) != nil {
		return nil, false
	}
	m, ok := o.v.(Map)
	return m, ok && len(m) > 0
}

// ordered is a JSON value as the emitter writes it: an object as a Map in the order written, and a number as written.
type ordered struct{ v any }

func (o *ordered) UnmarshalJSONFrom(d *jsontext.Decoder) (err error) {
	o.v, err = read(d, 0)
	return err
}

// errDeep is a body nested past maxDepth.
var errDeep = errors.New("author: a body nested too deep")

// read reads the next JSON value, a nesting of at most maxDepth levels, so that a body cannot overrun the stack.
func read(d *jsontext.Decoder, depth int) (any, error) {
	if k := d.PeekKind(); (k == '{' || k == '[') && depth >= maxDepth {
		return nil, errDeep
	}
	t, err := d.ReadToken()
	if err != nil {
		return nil, err
	}
	switch t.Kind() {
	case '{':
		out := Map{}
		for d.PeekKind() != '}' {
			k, err := d.ReadToken()
			if err != nil {
				return nil, err
			}
			name := k.String()
			v, err := read(d, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, Member{name, v})
		}
		_, err = d.ReadToken()
		return out, err
	case '[':
		out := List{}
		for d.PeekKind() != ']' {
			v, err := read(d, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		_, err = d.ReadToken()
		return out, err
	case '0':
		return Raw(t.String()), nil
	case 'n':
		return Raw("null"), nil
	case 't', 'f':
		return t.Bool(), nil
	}
	return t.String(), nil
}
