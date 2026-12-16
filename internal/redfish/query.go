// SPDX-License-Identifier: BSD-3-Clause

package redfish

import (
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ErrQuery is a query string that cannot be read. It quotes nothing of the query.
var ErrQuery = errors.New("redfish: the query cannot be read")

// Expand is an $expand parameter: which references it expands, '.' those outside Links, '~' those in Links, '*'
// both, and how many levels deep.
type Expand struct {
	Kind   byte
	Levels int
}

// Query is a request's query string as Redfish reads it, each name and value percent-decoded once. Names are
// matched with case. A parameter whose name does not start with $ and is not only says nothing.
type Query struct {
	Expand    *Expand
	Select    []string // the properties named, in the order given, each once, at most maxSelect of maxSegments each
	Top, Skip *int
	Only      bool
	Unknown   bool // a $ parameter Redfish does not define, or one this reader does not take
}

// ParseQuery reads raw, the query string without its '?'. An empty raw is no query. A name is read once decoded and
// holds no '='; a $ parameter given twice, as decoded, or with a value it cannot take, makes the query unreadable.
func ParseQuery(raw string) (Query, error) {
	var q Query
	if raw == "" {
		return q, nil
	}
	var seen struct{ expand, sel, top, skip, only bool }
	for part := range strings.SplitSeq(raw, "&") {
		name, value, has := strings.Cut(part, "=")
		name, nameErr := decode(name)
		value, valueErr := decode(value)
		if part == "" || name == "" || nameErr != nil || valueErr != nil || strings.Contains(name, "=") {
			return Query{}, ErrQuery
		}
		var ok bool
		switch name {
		case "$expand":
			var e Expand
			e, ok = parseExpand(value)
			ok, seen.expand = ok && has && !seen.expand, true
			q.Expand = &e
		case "$select":
			q.Select, ok = parseSelect(value)
			ok, seen.sel = ok && has && !seen.sel, true
		case "$top", "$skip":
			var n int
			n, ok = parseCount(value)
			ok = ok && has
			if name == "$top" {
				ok, seen.top, q.Top = ok && !seen.top, true, &n
			} else {
				ok, seen.skip, q.Skip = ok && !seen.skip, true, &n
			}
		case "only":
			ok, seen.only, q.Only = !has && !seen.only, true, true
		default:
			ok, q.Unknown = true, q.Unknown || strings.HasPrefix(name, "$")
		}
		if !ok {
			return Query{}, ErrQuery
		}
	}
	return q, nil
}

// decode percent-decodes s once; a plus stays a plus.
func decode(s string) (string, error) {
	if !strings.Contains(s, "%") {
		return s, nil
	}
	return url.PathUnescape(s)
}

// maxSelect is the most names one $select may give, and maxSegments the most path segments one name may hold.
const (
	maxSelect   = 256
	maxSegments = 16
)

// parseCount reads s as a count: ASCII digits only, no sign.
func parseCount(s string) (int, bool) {
	if s == "" || strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' }) {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

// parseExpand reads s as ".", "~" or "*", then optionally "($levels=n)".
func parseExpand(s string) (Expand, bool) {
	if s == "" || strings.IndexByte(".~*", s[0]) < 0 {
		return Expand{}, false
	}
	e := Expand{Kind: s[0], Levels: 1}
	if len(s) == 1 {
		return e, true
	}
	digits, ok := strings.CutPrefix(s[1:], "($levels=")
	digits, closed := strings.CutSuffix(digits, ")")
	if !ok || !closed {
		return Expand{}, false
	}
	var counted bool
	e.Levels, counted = parseCount(digits)
	return e, counted && (digits[0] != '0' || len(digits) == 1)
}

// parseSelect reads s as at most maxSelect property names, comma separated, none empty, repeated, holding a control
// character, or of more than maxSegments segments.
func parseSelect(s string) ([]string, bool) {
	if !utf8.ValidString(s) || strings.Count(s, ",") >= maxSelect {
		return nil, false
	}
	names := strings.Split(s, ",")
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		if n == "" || seen[n] || strings.Count(n, "/") >= maxSegments ||
			strings.ContainsFunc(n, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return nil, false
		}
		seen[n] = true
	}
	return names, true
}

// CanonicalQuery is raw, a query string, as its parameters each decoded once and ordered, so that two spellings of one
// set of parameters are one. It reports false for a query with an escape that cannot be read, or that decodes to a
// control byte, which could pass for the separators of the form.
func CanonicalQuery(raw string) (string, bool) {
	if raw == "" {
		return "", true
	}
	parts := strings.Split(raw, "&")
	for i, p := range parts {
		name, value, has := strings.Cut(p, "=")
		name, nameErr := url.PathUnescape(name)
		value, valueErr := url.PathUnescape(value)
		if nameErr != nil || valueErr != nil || strings.ContainsFunc(name+value, func(c rune) bool { return c < ' ' }) {
			return "", false
		}
		parts[i] = name + "\x00" + value
		if has {
			parts[i] += "\x00="
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, "\x01"), true
}
