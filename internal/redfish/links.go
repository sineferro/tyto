// SPDX-License-Identifier: BSD-3-Clause

package redfish

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Link is a link found in a JSON body: where it sits, as a JSON pointer, and its text as written.
// Rule is why its key is never fetched: action, sse, upload, attachment, image or uri; empty for a
// link to follow.
type Link struct{ Pointer, Raw, Rule string }

// Doc is what a JSON body holds for a crawl: its links, in document order, and its top-level
// @odata.type, when a string, Members@odata.count, when an integer, and the length of its Members,
// and whether that is an empty array. A field given twice counts as it was given last.
type Doc struct {
	Links        []Link
	Type         string
	Count        *int
	Members      int
	EmptyMembers bool
}

// Seeds are the paths a crawl reads whether linked or not, in this order.
var Seeds = []string{"/redfish", "/redfish/v1/", "/redfish/v1/$metadata", "/redfish/v1/odata", "/redfish/v1/Registries",
	"/redfish/v1/JsonSchemas"}

// MaxLink is the longest link a crawl may fetch.
const MaxLink = 2 << 10

// The defaults of capture's bounds on the links a crawl holds, on the members it follows per collection that
// is not a log, and on the changes its second pass keeps per resource, which the fixture builder applies as well.
const (
	DefaultMaxLinks     = 500000
	DefaultMaxLinkBytes = 256 << 20
	DefaultMaxMembers   = 2000
	DefaultPass2Changes = 10000
)

// The bounds that keep a hostile body from sizing what a walk holds.
const (
	maxDepth   = 64
	maxPointer = 1 << 10
)

// Parse reads body as tokens, so nothing is decoded and re-encoded. Its links are every @odata.id,
// Members@odata.nextLink, @odata.nextLink and @Redfish.ActionInfo value, each target under Actions,
// each Uri under a registry's Location, and each string under a key whose link is never fetched. It
// keeps at most most of them, in order, and none once the bytes of the pointers and links it keeps
// have passed room. A body nested deeper than 64 levels, or holding a link whose pointer is over 1 KiB,
// is refused.
func Parse(body []byte, most int, room int64) (Doc, error) {
	w := walker{dec: json.NewDecoder(bytes.NewReader(body)), most: most, room: room}
	w.dec.UseNumber()
	if _, _, err := w.value(false, false); err != nil {
		return Doc{}, err
	}
	switch _, err := w.dec.Token(); err {
	case io.EOF:
		return w.doc, nil
	case nil:
		return Doc{}, errors.New("redfish: more after the body")
	default:
		return Doc{}, err
	}
}

// Links is Parse's links, all of them.
func Links(body []byte) ([]Link, error) {
	doc, err := Parse(body, math.MaxInt, math.MaxInt64)
	return doc.Links, err
}

type walker struct {
	dec   *json.Decoder
	path  []string // of the value being read
	depth int      // the objects and arrays the value being read is in
	most  int
	room  int64 // less the bytes kept
	doc   Doc
}

// value reads one value. It returns its token, the opening one for an object or an array, and an
// array's length. A registry entry is an object directly in the top-level Location array.
func (w *walker) value(inActions, registryEntry bool) (json.Token, int, error) {
	tok, err := w.dec.Token()
	if err != nil {
		return nil, 0, err
	}
	if tok == json.Delim('{') || tok == json.Delim('[') {
		if w.depth++; w.depth > maxDepth {
			return nil, 0, errors.New("redfish: a body nested too deep")
		}
		defer func() { w.depth-- }()
	}
	switch tok {
	case json.Delim('{'):
		return tok, 0, w.object(inActions, registryEntry)
	case json.Delim('['):
		n, err := w.array(inActions)
		return tok, n, err
	}
	return tok, 0, nil
}

func (w *walker) object(inActions, registryEntry bool) error {
	top := len(w.path) == 0
	for w.dec.More() {
		tok, err := w.dec.Token()
		if err != nil {
			return err
		}
		key := tok.(string)
		w.path = append(w.path, key)
		v, n, err := w.value(inActions || key == "Actions", false)
		if err != nil {
			return err
		}
		if rule, ok := keyRule(key, inActions, registryEntry); ok {
			if s, isString := v.(string); isString {
				n := pointerLen(w.path)
				if n > maxPointer {
					return errors.New("redfish: a link's pointer is too long")
				}
				if len(w.doc.Links) < w.most && w.room >= 0 {
					w.doc.Links = append(w.doc.Links, Link{Pointer: Pointer(w.path...), Raw: s, Rule: rule})
					w.room -= int64(n + len(s))
				}
			}
		}
		if top {
			w.topLevel(key, v, n)
		}
		w.path = w.path[:len(w.path)-1]
	}
	_, err := w.dec.Token()
	return err
}

// topLevel notes a top-level field the crawl reads: v is its token, and n its length if an array.
func (w *walker) topLevel(key string, v json.Token, n int) {
	switch key {
	case "@odata.type":
		w.doc.Type, _ = v.(string)
	case "Members@odata.count":
		w.doc.Count = nil
		if num, ok := v.(json.Number); ok {
			if c, err := strconv.Atoi(string(num)); err == nil {
				w.doc.Count = &c
			}
		}
	case "Members":
		w.doc.Members, w.doc.EmptyMembers = n, v == json.Delim('[') && n == 0
	}
}

func (w *walker) array(inActions bool) (int, error) {
	registry := len(w.path) == 1 && w.path[0] == "Location"
	i := 0
	for ; w.dec.More(); i++ {
		w.path = append(w.path, strconv.Itoa(i))
		if _, _, err := w.value(inActions, registry); err != nil {
			return 0, err
		}
		w.path = w.path[:len(w.path)-1]
	}
	_, err := w.dec.Token()
	return i, err
}

// keyRule says whether a string under key is a link, and the rule its key is never fetched by, if any.
func keyRule(key string, inActions, registryEntry bool) (rule string, link bool) {
	switch key {
	case "@odata.id", "Members@odata.nextLink", "@odata.nextLink", "@Redfish.ActionInfo":
		return "", true
	case "target":
		return "action", inActions
	case "Uri":
		if registryEntry {
			return "", true
		}
	case "ServerSentEventUri":
		return "sse", true
	case "HttpPushUri", "MultipartHttpPushUri":
		return "upload", true
	case "AdditionalDataURI":
		return "attachment", true
	case "Image":
		return "image", true
	}
	for _, suffix := range []string{"Uri", "URI", "Url", "URL"} {
		if strings.HasSuffix(key, suffix) {
			return "uri", true
		}
	}
	return "", false
}

// Member says whether a link at pointer is a member of its body: a top-level /Members/<n>/@odata.id.
func Member(pointer string) bool {
	n, ok := strings.CutPrefix(pointer, "/Members/")
	n, ok2 := strings.CutSuffix(n, "/@odata.id")
	_, err := strconv.ParseUint(n, 10, 64)
	return ok && ok2 && err == nil
}

// pointerLen is the length of path's pointer, without building it.
func pointerLen(path []string) int {
	n := 0
	for _, p := range path {
		n += 1 + len(p) + strings.Count(p, "~") + strings.Count(p, "/")
	}
	return n
}

// Skip says whether a crawl leaves l unfetched whatever else links to it: external when it names
// another service; else skipped, with its key's rule, or with a rule of its path: session for a
// direct child of the session collection sessions, action for a path with an Actions segment, or
// outside. Both are empty for a link the crawl may fetch.
func Skip(l Link, sessions string) (action, rule string) {
	return skip(l, sessions, false)
}

// Seedable says whether path may be a seed: Skip would leave it fetchable, or skips it only for lying
// outside /redfish, and it is absolute.
func Seedable(path string) bool {
	action, _ := skip(Link{Raw: path}, "", true)
	return action == "" && strings.HasPrefix(path, "/")
}

func skip(l Link, sessions string, anywhere bool) (action, rule string) {
	ref := ParseRef(l.Raw)
	switch {
	case ref.External:
		return "external", ""
	case l.Rule != "":
		return "skipped", l.Rule
	}
	path, query, _ := strings.Cut(ref.Key, "?")
	segments := strings.Split(path, "/")
	switch {
	case sessionChild(segments, sessions):
		return "skipped", "session"
	case slices.ContainsFunc(segments, func(s string) bool { return unescaped(s) == "Actions" }):
		return "skipped", "action"
	case outside(l.Raw, path, query, segments, anywhere):
		return "skipped", "outside"
	}
	return "", ""
}

// SessionChild says whether path names a direct child of the session collection sessions, as Skip judges one: each
// segment compared decoded and without case, any query and trailing slashes aside.
func SessionChild(path, sessions string) bool {
	key, _, _ := strings.Cut(ParseRef(path).Key, "?")
	return sessionChild(strings.Split(key, "/"), sessions)
}

// sessionChild says whether a path of segments names a direct child of the collection sessions, each
// segment compared decoded and without case.
func sessionChild(segments []string, sessions string) bool {
	if sessions == "" {
		return false
	}
	coll := strings.Split(strings.TrimSuffix(sessions, "/"), "/")
	if len(segments) != len(coll)+1 {
		return false
	}
	child := segments[len(coll)]
	return child != "" && !isDot(child) && slices.EqualFunc(segments[:len(coll)], coll, func(a, b string) bool {
		return strings.EqualFold(unescaped(a), unescaped(b))
	})
}

func outside(raw, path, query string, segments []string, anywhere bool) bool {
	upper := strings.ToUpper(path)
	return !anywhere && path != "/redfish" && !strings.HasPrefix(path, "/redfish/") || len(raw) > MaxLink ||
		slices.ContainsFunc(segments[1:], func(s string) bool { return s == "" || isDot(s) }) ||
		strings.Contains(upper, "%2F") || strings.Contains(upper, "%5C") ||
		strings.ContainsFunc(path+query, func(c rune) bool { return c <= ' ' || c >= 0x7f || c == '\\' })
}

func isDot(segment string) bool {
	d := unescaped(segment)
	return d == "." || d == ".."
}

// unescaped is segment with its percent-encoding decoded, or as written when it does not decode.
func unescaped(segment string) string {
	if d, err := url.PathUnescape(segment); err == nil {
		return d
	}
	return segment
}

// Ref is a link normalised: Key is what it names, with any fragment and every trailing slash
// removed and the query and percent-encoding kept as written, so a key parses to itself. An
// external link is kept whole.
type Ref struct {
	Key      string
	Fragment bool // it had a #fragment
	Slash    bool // it had trailing slashes
	External bool // it has a scheme, so it names another service
}

// ParseRef normalises raw.
func ParseRef(raw string) Ref {
	if hasScheme(raw) || strings.HasPrefix(raw, "//") {
		return Ref{Key: raw, External: true}
	}
	rest, _, fragment := strings.Cut(raw, "#")
	path, _, _ := strings.Cut(rest, "?")
	ref := Ref{Key: rest, Fragment: fragment}
	if trimmed := strings.TrimRight(path, "/"); trimmed != path && trimmed != "" {
		ref.Key, ref.Slash = trimmed+rest[len(path):], true
	}
	return ref
}

// hasScheme is true when raw starts with an RFC 3986 scheme and a colon.
func hasScheme(raw string) bool {
	for i, c := range raw {
		switch {
		case c == ':':
			return i > 0
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		case i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'):
		default:
			return false
		}
	}
	return false
}
