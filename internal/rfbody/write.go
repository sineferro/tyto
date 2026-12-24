// SPDX-License-Identifier: BSD-3-Clause

package rfbody

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/redfish"
)

// Set is one value a write's body sets: where it sits, as a JSON Pointer into the body's object, and its JSON text
// as sent. An object is not a value: its members are. An array is one.
type Set struct {
	Pointer string
	Value   json.RawMessage
}

// The bounds on a write's body, beyond its size: how deep it nests, arrays included, how many values it sets, and
// how long the pointer to one may be.
const (
	maxSetDepth   = 8
	maxSets       = 4096
	maxSetPointer = 1024
)

// Sets reads a write's body: every value it sets, in order, each named by its JSON Pointer; an empty body sets
// none. It refuses anything but one JSON object within the bounds: a key twice in one object, arrays' objects
// included, a key holding a control character or a bidirectional formatting character, a lone surrogate anywhere,
// bytes that are not UTF-8, or anything after the object. What it takes, VisitScalars reads.
func Sets(body []byte) ([]Set, bool) {
	if len(body) == 0 {
		return nil, true
	}
	if !utf8.Valid(body) || len(bytes.TrimSpace(body)) == 0 ||
		VisitScalars(body, len(body), func([]byte, byte, redfish.Span) error { return nil }) != nil {
		return nil, false
	}
	p := &setParser{dec: json.NewDecoder(bytes.NewReader(body)), body: body}
	if tok, err := p.dec.Token(); err != nil || tok != json.Delim('{') || !p.members("", 1) {
		return nil, false
	}
	if _, err := p.dec.Token(); err != io.EOF {
		return nil, false
	}
	return p.out, true
}

// Settable says whether value, one JSON value, is one a write's body could set at a property of its object.
func Settable(value []byte) bool {
	if !json.Valid(value) {
		return false
	}
	_, ok := Sets(slices.Concat([]byte(`{"v":`), value, []byte(`}`)))
	return ok
}

type setParser struct {
	dec  *json.Decoder
	body []byte
	out  []Set
}

// key reads the next object key, refusing one the body may not hold or that an object already has.
func (p *setParser) key(seen map[string]bool) (string, bool) {
	tok, err := p.dec.Token()
	k, isKey := tok.(string)
	// A lone surrogate decodes to U+FFFD, so that character is refused too.
	bad := strings.ContainsFunc(k, func(r rune) bool {
		return r < 0x20 || r >= 0x7f && r <= 0x9f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 ||
			r == utf8.RuneError
	})
	if err != nil || !isKey || bad || seen[k] {
		return "", false
	}
	seen[k] = true
	return k, true
}

// members reads the members of an object at depth whose opening brace is read, and its closing brace.
func (p *setParser) members(prefix string, depth int) bool {
	if depth > maxSetDepth {
		return false
	}
	seen := map[string]bool{}
	for p.dec.More() {
		k, ok := p.key(seen)
		if !ok {
			return false
		}
		ptr := prefix + redfish.Pointer(k)
		if len(ptr) > maxSetPointer {
			return false
		}
		start := p.dec.InputOffset()
		tok, err := p.dec.Token()
		if err != nil {
			return false
		}
		if tok == json.Delim('{') && p.dec.More() {
			if !p.members(ptr, depth+1) {
				return false
			}
			continue
		}
		if !p.rest(tok, depth) || len(p.out) == maxSets {
			return false
		}
		raw := bytes.Trim(p.body[start:p.dec.InputOffset()], " \t\r\n:")
		p.out = append(p.out, Set{Pointer: ptr, Value: json.RawMessage(raw)})
	}
	_, err := p.dec.Token()
	return err == nil
}

// rest reads what follows tok, the first token of a value held in a container at depth.
func (p *setParser) rest(tok json.Token, depth int) bool {
	if tok != json.Delim('[') && tok != json.Delim('{') {
		return true
	}
	if depth+1 > maxSetDepth {
		return false
	}
	seen := map[string]bool{}
	for p.dec.More() {
		if tok == json.Delim('{') {
			if _, ok := p.key(seen); !ok {
				return false
			}
		}
		next, err := p.dec.Token()
		if err != nil || !p.rest(next, depth+1) {
			return false
		}
	}
	_, err := p.dec.Token()
	return err == nil
}
