// SPDX-License-Identifier: BSD-3-Clause

package redfish

import "strings"

var (
	escaper   = strings.NewReplacer("~", "~0", "/", "~1")
	unescaper = strings.NewReplacer("~1", "/", "~0", "~")
)

// Escape is a member's name as a pointer's reference token, with '~' written ~0 and '/' written ~1.
func Escape(name string) string { return escaper.Replace(name) }

// Unescape is a pointer's reference token with ~1 read as '/' and ~0 as '~', in one pass so that ~01 is "~1". Any other
// '~' stays as written: Tokens is the check that a pointer holds none.
func Unescape(token string) string { return unescaper.Replace(token) }

// Pointer is tokens as one pointer, each escaped as RFC 6901 writes it.
func Pointer(tokens ...string) string {
	var b strings.Builder
	for _, t := range tokens {
		b.WriteString("/" + Escape(t))
	}
	return b.String()
}

// Tokens are pointer's reference tokens, unescaped, and whether it is a pointer: empty, or each token after a '/',
// '~' only in ~0 and ~1, and no deeper than a body may be nested.
func Tokens(pointer string) ([]string, bool) {
	if pointer == "" {
		return nil, true
	}
	if pointer[0] != '/' || strings.Count(pointer, "/") > maxDepth {
		return nil, false
	}
	tokens := strings.Split(pointer[1:], "/")
	for i, t := range tokens {
		if strings.Contains(escapes.Replace(t), "~") {
			return nil, false
		}
		tokens[i] = Unescape(t)
	}
	return tokens, true
}

var escapes = strings.NewReplacer("~0", "", "~1", "")
