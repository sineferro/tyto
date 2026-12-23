// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/yamlread"
)

// Member is one key of a Map and its value.
type Member struct {
	Key string
	Val any
}

// Map is a mapping that keeps its keys in the order written.
type Map []Member

// List is a sequence.
type List []any

// Raw is a scalar written as it is: a number, or null, as JSON writes it. A caller gives only text that reads back as
// the scalar it means.
type Raw string

// document is a file of the roost of the kind given, with its members after the version and the kind.
func document(kind string, members ...Member) Map {
	return append(Map{{"apiVersion", yamlread.APIVersion}, {"kind", kind}}, members...)
}

// The emitter writes the one block style, two spaces to a level, with every string that could be read as another type
// quoted. It exists because the YAML library writes a struct's zero fields and sorts nothing a reader would expect, and
// a file a characteriser edits by hand must carry neither.
var (
	plainKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	plainVal = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_./-]*$`)
	reserved = map[string]bool{"y": true, "n": true, "yes": true, "no": true, "true": true, "false": true, "on": true,
		"off": true, "null": true}
)

// maxImplicit is the longest a key may be written before its colon, YAML's bound on an implicit key: one longer is
// written as an explicit key, which YAML does not bound.
const maxImplicit = 1024

// Emit is v as YAML: a Map, a List, a string, an int, a bool or a Raw. An empty Map or List is written as nothing but its
// brackets, so a caller leaves what is empty out.
func Emit(v any) []byte {
	var b strings.Builder
	value(&b, v, 0, false)
	return []byte(b.String())
}

// value writes v at depth, after a key or a dash when inline, whose line it continues.
func value(b *strings.Builder, v any, depth int, inline bool) {
	pad := strings.Repeat("  ", depth)
	switch v := v.(type) {
	case Map:
		if len(v) == 0 {
			b.WriteString(" {}\n")
			return
		}
		if inline {
			b.WriteString("\n")
		}
		for _, m := range v {
			k := key(m.Key)
			if len(k) > maxImplicit {
				k = "? " + k + "\n" + pad
			}
			b.WriteString(pad + k + ":")
			value(b, m.Val, depth+1, true)
		}
	case List:
		if len(v) == 0 {
			b.WriteString(" []\n")
			return
		}
		if line, ok := flow(v); ok {
			b.WriteString(" " + line + "\n")
			return
		}
		if inline {
			b.WriteString("\n")
		}
		for _, e := range v {
			b.WriteString(pad + "-")
			item(b, e, depth+1)
		}
	default:
		b.WriteString(" " + scalar(v) + "\n")
	}
}

// flow is a list of scalars that fit a line as one, in flow style, and whether it is one.
func flow(l List) (string, bool) {
	parts := make([]string, len(l))
	n := 0
	for i, e := range l {
		switch e.(type) {
		case Map, List:
			return "", false
		}
		if parts[i] = scalar(e); n+len(parts[i]) > 80 {
			return "", false
		}
		n += len(parts[i]) + 2
	}
	return "[" + strings.Join(parts, ", ") + "]", true
}

// item writes a sequence entry, a mapping's first key on the dash's line.
func item(b *strings.Builder, e any, depth int) {
	m, ok := e.(Map)
	if !ok || len(m) == 0 {
		value(b, e, depth, true)
		return
	}
	var inner strings.Builder
	value(&inner, m, depth, false)
	b.WriteString(" " + strings.TrimPrefix(inner.String(), strings.Repeat("  ", depth)))
}

func key(k string) string {
	if plainKey.MatchString(k) && !reserved[strings.ToLower(k)] {
		return k
	}
	return quote(k)
}

func scalar(v any) string {
	switch v := v.(type) {
	case string:
		if plainVal.MatchString(v) && !reserved[strings.ToLower(v)] {
			return v
		}
		return quote(v)
	case Raw:
		return string(v)
	case int:
		return strconv.Itoa(v)
	case bool:
		return strconv.FormatBool(v)
	}
	panic("author: a value the emitter does not write")
}

// quote is s in double quotes, ASCII only: a byte that is not UTF-8 is written as the replacement character, which is
// the one thing a document cannot hold the other way.
func quote(s string) string {
	return strconv.QuoteToASCII(strings.ToValidUTF8(s, "\ufffd"))
}
