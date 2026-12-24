// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/rules"
)

// maxList is the most bytes a denylist or a waiver file holds.
const maxList = 1 << 20

// Waiver is one entry of a waiver file: the finding it waives, by its place (file, pointer, offset in the value and
// matcher), and why. A credential finding's waiver also gives the member name the value is under and its length,
// and waives only a value that matches both.
type Waiver struct {
	File    string `json:"file"`
	Pointer string `json:"pointer"`
	Offset  int    `json:"offset"`
	Matcher string `json:"matcher"`
	Name    string `json:"name,omitzero"`
	Length  int    `json:"length,omitzero"`
	Reason  string `json:"reason"`
}

var errList = errors.New("sanitize: not a list file")

// decodeStrict reads one JSON object holding only v's fields, named exactly, each once.
func decodeStrict(line []byte, v any) error {
	if json.Unmarshal(line, v, json.RejectUnknownMembers(true)) != nil {
		return errList
	}
	return nil
}

// ParseWaivers reads a waiver file: its version line, then one waiver a line.
func ParseWaivers(data []byte) ([]Waiver, error) {
	if len(data) > maxList {
		return nil, errList
	}
	var out []Waiver
	headed := false
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if !headed {
			var h struct {
				Waivers int `json:"waivers"`
			}
			if err := decodeStrict(line, &h); err != nil || h.Waivers != 2 {
				return nil, errList
			}
			headed = true
			continue
		}
		var w Waiver
		if err := decodeStrict(line, &w); err != nil || w.Matcher != credMatcher && (w.Name != "" || w.Length != 0) {
			return nil, errList
		}
		out = append(out, w)
	}
	if !headed {
		return nil, errList
	}
	return out, nil
}

// ParseDenylist reads a denylist: one word a line.
func ParseDenylist(data []byte) ([]string, error) {
	if len(data) > maxList {
		return nil, errList
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if w := strings.TrimSpace(line); w != "" {
			out = append(out, w)
		}
	}
	return out, nil
}

// jsonDecoder reads a body the one way every reader of a body here does.
func jsonDecoder(body []byte) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
}

const bom = "\xef\xbb\xbf"

// cutBOM is body without one leading UTF-8 byte-order mark, which RFC 8259 lets a reader ignore, and whether it had one.
func cutBOM(body []byte) ([]byte, bool) {
	rest, ok := bytes.CutPrefix(body, []byte(bom))
	return rest, ok
}

// maxDepth is the deepest a body nests and is read as JSON, as the capture's crawl reads one, which keeps every
// pointer short.
const maxDepth = 64

// validJSON says whether body is one JSON value, nested at most maxDepth deep, as the rules and the sweep read
// one.
func validJSON(body []byte) bool { return depthOf(body) >= 0 }

// depthOf is how deep the brackets of body nest when it is one JSON value as validJSON reads one, else -1.
func depthOf(body []byte) int {
	d := jsonDecoder(body)
	most := 0
	for {
		if _, err := d.ReadToken(); err != nil || d.StackDepth() > maxDepth {
			return -1
		}
		if most = max(most, d.StackDepth()); d.StackDepth() == 0 {
			break
		}
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return -1
	}
	return most
}

// eachJSONString calls each of fs with each string of a JSON text, member names included, and with each number, in
// order, as far as it reads as JSON. The path they are given is reused after they return.
func eachJSONString(body []byte, fs ...func(rules.Leaf) error) error {
	_, err := (*rules.Set)(nil).Scan(body, false, nil, func(l rules.Leaf) error {
		for _, f := range fs {
			if err := f(l); err != nil {
				return err
			}
		}
		return nil
	})
	return err
}

// pointerOf is the JSON pointer of path.
func pointerOf(path []string) string {
	return redfish.Pointer(path...)
}

func appendQuoted(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	for i := range len(s) {
		switch c := s[i]; {
		case c == '"' || c == '\\':
			dst = append(dst, '\\', c)
		case c < 0x20:
			dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&15])
		default:
			dst = append(dst, c)
		}
	}
	return append(dst, '"')
}

// rewriteStrings passes each string value and each number of a JSON text through rewrite, re-encoding only a string
// whose value changed, so no other byte moves, and returns the number changed. A number rewrite gives a number.
// rewrite is given which segments of the path are array indexes, and the offset of the value; a member name that names
// gives back changed is rewritten too. It reports to hit, in the one pass, what set classes, each hit before the
// string it is at is rewritten.
func rewriteStrings(body []byte, set *rules.Set, hit func(rules.Hit),
	rewrite func(v string, path []string, index []bool, at int, number bool) string,
	names func(v string, path []string, index []bool) string) ([]byte, int, error) {
	var out []byte
	last, changed := 0, 0
	_, err := set.Scan(body, false, hit, func(s rules.Leaf) error {
		v := string(body[s.Start:s.End])
		if !s.Number {
			v = rules.Unquote(body[s.Start:s.End])
		}
		r := v
		switch {
		case s.Name && names != nil:
			r = names(v, s.Names, s.Index)
		case !s.Name:
			r = rewrite(v, s.Names, s.Index, s.Start, s.Number)
		}
		if r == v {
			return nil
		}
		if out == nil {
			out = make([]byte, 0, len(body)+len(body)/8)
		}
		out = append(out, body[last:s.Start]...)
		if s.Number {
			out = append(out, r...)
		} else {
			out = appendQuoted(out, r)
		}
		last = s.End
		changed++
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	if out == nil {
		return body, 0, nil
	}
	return append(out, body[last:]...), changed, nil
}
