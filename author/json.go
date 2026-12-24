// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"strconv"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/platform/profile"
)

// maxDepth is the deepest a body may nest.
const maxDepth = 56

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
	return m, ok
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

// links are the @odata.id of each entry of the array member name of m.
func links(m Map, name string) []string {
	var out []string
	l, _ := memberOf(m, name).(List)
	for _, e := range l {
		if e, ok := e.(Map); ok {
			if id, ok := memberOf(e, "@odata.id").(string); ok {
				out = append(out, id)
			}
		}
	}
	return out
}

// memberOf is the value of the member name of m, nil where it has none.
func memberOf(m Map, name string) any {
	for _, x := range m {
		if x.Key == name {
			return x.Val
		}
	}
	return nil
}

// textAt is the string a JSON body holds at pointer, and whether it holds one.
func textAt(body []byte, pointer string) (string, bool) {
	at, err := redfish.Locate(body, pointer)
	var text string
	if err != nil || body[at.Start] != '"' || redfish.Strict(body[at.Start:at.End], at.End-at.Start, &text) != nil {
		return "", false
	}
	return text, true
}

// imageBytes is the longest name of an image a key's pattern cuts.
var imageBytes = profile.ImageBytes()

// imageTextAt is the string a JSON body holds at pointer where it may name an image, and whether it holds one: a text
// longer than a key's pattern cuts names none.
func imageTextAt(body []byte, pointer string) (string, bool) {
	text, ok := textAt(body, pointer)
	return text, ok && len(text) <= imageBytes
}

// jsonOf is v, as object reads it, written as compact JSON in the order read.
func jsonOf(v any) []byte {
	var b bytes.Buffer
	var write func(v any)
	str := func(s string) {
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(s)
		b.Truncate(b.Len() - 1)
	}
	write = func(v any) {
		switch v := v.(type) {
		case Map:
			b.WriteByte('{')
			for i, m := range v {
				if i > 0 {
					b.WriteByte(',')
				}
				str(m.Key)
				b.WriteByte(':')
				write(m.Val)
			}
			b.WriteByte('}')
		case List:
			b.WriteByte('[')
			for i, e := range v {
				if i > 0 {
					b.WriteByte(',')
				}
				write(e)
			}
			b.WriteByte(']')
		case string:
			str(v)
		case Raw:
			b.WriteString(string(v))
		case bool:
			b.WriteString(strconv.FormatBool(v))
		}
	}
	write(v)
	return b.Bytes()
}
