// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"encoding/json"
	"slices"
	"strings"
)

const (
	maxDepth    = 64   // containers deep a scan follows; past it, it stops
	maxKeyBytes = 128  // of a key kept to be compared: no key a scan wants is longer
	maxValBytes = 2048 // of a value kept: no path a scan wants is longer
)

// members finds the string values of the members of JSON as it streams by, holding no more than a key and one
// wanted value. It is lenient: input that is not JSON ends in nothing, never an error.
type members struct {
	want func(key string) bool
	got  func(key, value string)

	dead     bool
	depth    int
	object   [maxDepth]bool // whether each open container is an object
	inString bool
	isKey    bool
	escaped  bool
	keyNext  bool // the next string is a key
	haveKey  bool
	key      string
	capture  bool
	over     bool
	buf      []byte
}

func (m *members) Write(p []byte) (int, error) {
	for _, c := range p {
		if m.dead {
			break
		}
		if m.inString {
			m.inside(c)
		} else {
			m.outside(c)
		}
	}
	return len(p), nil
}

func (m *members) inside(c byte) {
	if m.escaped {
		m.escaped = false
		m.keep(c)
		return
	}
	switch c {
	case '\\':
		m.escaped = true
		m.keep(c)
	case '"':
		m.inString = false
		m.end()
	default:
		m.keep(c)
	}
}

func (m *members) keep(c byte) {
	if !m.capture {
		return
	}
	limit := maxValBytes
	if m.isKey {
		limit = maxKeyBytes
	}
	if len(m.buf) >= limit {
		m.over = true
		return
	}
	m.buf = append(m.buf, c)
}

func (m *members) end() {
	if m.isKey {
		m.key, m.haveKey = "", false
		if !m.over {
			m.key = m.unquote()
		}
		return
	}
	if m.capture && !m.over && m.haveKey {
		m.got(m.key, m.unquote())
	}
	m.haveKey = false
}

func (m *members) unquote() string {
	var s string
	if json.Unmarshal(append(append([]byte{'"'}, m.buf...), '"'), &s) != nil {
		return ""
	}
	return s
}

func (m *members) outside(c byte) {
	switch c {
	case '"':
		m.inString, m.escaped, m.over, m.buf = true, false, false, m.buf[:0]
		m.isKey = m.keyNext
		m.keyNext = false
		m.capture = m.isKey || m.haveKey && m.want(m.key)
	case '{', '[':
		if m.depth == maxDepth {
			m.dead = true
			return
		}
		m.object[m.depth] = c == '{'
		m.depth++
		m.keyNext, m.haveKey = c == '{', false
	case '}', ']':
		m.depth = max(0, m.depth-1)
		m.keyNext, m.haveKey = false, false
	case ',':
		m.keyNext, m.haveKey = m.depth > 0 && m.object[m.depth-1], false
	case ':':
		m.haveKey = m.key != "" && m.depth > 0 && m.object[m.depth-1]
	case ' ', '\t', '\r', '\n':
	default:
		m.haveKey = false
	}
}

// uploadScanner learns upload targets from a JSON answer as it streams by, and counts the links it names in
// absolute form.
type uploadScanner struct {
	// noTargets counts links alone.
	noTargets bool

	m     members
	paths []string
	// abs is how many link values name an authority.
	abs int
}

func (u *uploadScanner) Write(p []byte) (int, error) {
	if u.m.want == nil {
		u.m.want = func(key string) bool {
			return isLink(key) || !u.noTargets && strings.HasSuffix(key, "PushUri")
		}
		u.m.got = u.found
	}
	return u.m.Write(p)
}

// isLink says whether a member of key names a link a client may follow: an @odata.id, a next page, a
// navigation link or a task monitor.
func isLink(key string) bool {
	return key == "@odata.id" || key == "TaskMonitor" || strings.HasSuffix(key, "@odata.nextLink") ||
		strings.HasSuffix(key, "@odata.navigationLink")
}

func (u *uploadScanner) found(key, value string) {
	if isLink(key) {
		if _, _, ok := afterAuthority(value); ok {
			u.abs++
		}
		return
	}
	path := value
	if _, rest, ok := afterAuthority(value); ok {
		path = rest
	}
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	if strings.HasPrefix(path, "/") && len(u.paths) < MaxUploadURIs && !slices.Contains(u.paths, path) {
		u.paths = append(u.paths, path)
	}
}

// AbsoluteLinks counts the links a JSON answer names in absolute form, as a line's absIds does.
func AbsoluteLinks(body []byte) int {
	u := uploadScanner{noTargets: true}
	_, _ = u.Write(body)
	return u.abs
}

// Paths are the upload targets found, as paths, at most MaxUploadURIs.
func (u *uploadScanner) Paths() []string { return u.paths }
