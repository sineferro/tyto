// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"slices"
	"strings"
)

// Encode writes v as controller c writes JSON: compact by default, every object's members sorted by name when sorted,
// and indented, by its indent or two spaces, when indented.
func Encode(v any, c AnswerStyle) []byte {
	out := encode(v, c.Encoding == "sorted")
	if c.Encoding == "indented" {
		var pretty bytes.Buffer
		_ = json.Indent(&pretty, out, "", strings.Repeat(" ", indent(c.Indent))) // encode writes valid JSON
		return pretty.Bytes()
	}
	return out
}

func indent(n *int) int {
	if n == nil {
		return 2
	}
	return *n
}

func encode(v any, sorted bool) []byte {
	switch v := v.(type) {
	case Object:
		ms := slices.Clone(v)
		if sorted {
			slices.SortStableFunc(ms, func(a, b Member) int { return strings.Compare(a.Name, b.Name) })
		}
		out := []byte("{")
		for i, m := range ms {
			if i > 0 {
				out = append(out, ',')
			}
			out, _ = jsontext.AppendQuote(out, m.Name)
			out = append(append(out, ':'), encode(m.Value, sorted)...)
		}
		return append(out, '}')
	case []any:
		out := []byte("[")
		for i, e := range v {
			if i > 0 {
				out = append(out, ',')
			}
			out = append(out, encode(e, sorted)...)
		}
		return append(out, ']')
	case string:
		out, _ := jsontext.AppendQuote(nil, v)
		return out
	case Number:
		return []byte(v)
	case bool:
		if v {
			return []byte("true")
		}
		return []byte("false")
	}
	return []byte("null")
}
