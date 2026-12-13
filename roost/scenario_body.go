// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// maxEncoded is the most bytes a body may be as encoded.
const maxEncoded = 64 << 10

// ErrBodyBound is a body that passed its bound as encoded.
var ErrBodyBound = errors.New("roost: a body past its bound as encoded")

// Values is the lookup of the placeholders a machine fixes before a run: {root}, the scenario's parameters as with
// gives them, and the roles it declares, as roles gives their paths. Any other name is not known.
func (s *Scenario) Values(with map[string]Param, roles map[string]string) func(name string) ([]byte, bool) {
	return func(name string) ([]byte, bool) {
		var v any
		switch p, ok := with[name]; {
		case name == "root":
			v = "/redfish/v1"
		case ok:
			if n, isNumber := p.Scalar.(Number); isNumber {
				return []byte(n), true
			}
			v = p.Scalar
			if p.IsList {
				v = p.List
				if p.List == nil {
					v = []string{}
				}
			}
		default:
			path, ok := roles[name]
			if !ok || !slices.Contains(s.Roles, name) {
				return nil, false
			}
			v = path
		}
		b, err := json.Marshal(v)
		return b, err == nil
	}
}

// FillText is s with each placeholder put the text of its value in, and whether lookup knew every one. Values are put in as
// they are and never read again for placeholders.
func FillText(s string, lookup func(name string) ([]byte, bool)) (string, bool) {
	var b strings.Builder
	last := 0
	for _, m := range Placeholder.FindAllStringSubmatchIndex(s, -1) {
		raw, ok := lookup(s[m[2]:m[3]])
		if !ok {
			return "", false
		}
		b.WriteString(s[last:m[0]])
		b.WriteString(asText(raw))
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String(), true
}

// asText is a JSON value as text: a string's own text, anything else as written.
func asText(raw []byte) string {
	var s string
	if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// EncodeBody is v, a value as a scenario holds one (nil, bool, Number, string, []any or Object), as compact JSON with
// each placeholder filled by lookup: a string that is exactly one placeholder takes the value's own JSON, any other
// string its text. settled is false, and body nil, when lookup does not know a name. Past 64 KiB as encoded it stops
// with ErrBodyBound.
func EncodeBody(v any, lookup func(name string) (raw []byte, ok bool)) (body []byte, settled bool, err error) {
	var out bytes.Buffer
	ok := encodeBody(v, lookup, &out)
	switch {
	case out.Len() > maxEncoded:
		return nil, false, ErrBodyBound
	case !ok || !json.Valid(out.Bytes()):
		return nil, false, nil
	}
	return out.Bytes(), true, nil
}

// typed is a string of a body as JSON: a string that is exactly one placeholder takes its value's type.
func typed(s string, lookup func(string) ([]byte, bool)) ([]byte, bool) {
	if m := Placeholder.FindStringSubmatchIndex(s); m != nil && m[0] == 0 && m[1] == len(s) {
		return lookup(s[m[2]:m[3]])
	}
	t, ok := FillText(s, lookup)
	if !ok {
		return nil, false
	}
	b, err := json.Marshal(t)
	return b, err == nil
}

func encodeBody(v any, lookup func(string) ([]byte, bool), out *bytes.Buffer) bool {
	if out.Len() > maxEncoded {
		return true // the caller sees the length
	}
	switch v := v.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(v))
	case Number:
		out.WriteString(string(v))
	case string:
		raw, ok := typed(v, lookup)
		out.Write(raw)
		return ok
	case []any:
		out.WriteByte('[')
		for i, e := range v {
			if i > 0 {
				out.WriteByte(',')
			}
			if !encodeBody(e, lookup, out) {
				return false
			}
		}
		out.WriteByte(']')
	case Object:
		out.WriteByte('{')
		for i, m := range v {
			if i > 0 {
				out.WriteByte(',')
			}
			k, _ := json.Marshal(m.Name)
			out.Write(k)
			out.WriteByte(':')
			if !encodeBody(m.Value, lookup, out) {
				return false
			}
		}
		out.WriteByte('}')
	default:
		return false
	}
	return true
}
