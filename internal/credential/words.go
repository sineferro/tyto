// SPDX-License-Identifier: BSD-3-Clause

package credential

import "strings"

// Reader is a kind of name read for a credential's. Each takes words of its own: a request says more of what it holds
// than an answer does, whose members are a BMC's to name.
type Reader uint8

// The readers.
const (
	Member     Reader = 1 << iota // a member of an answer's body
	Field                         // a member or a form field of a request's body
	HeaderName                    // a header
)

// words are the words that make a name that holds one read as a credential's, with the readers that take each.
var words = []struct {
	word string
	by   Reader
}{
	{"password", Member | Field},
	{"passwd", Member | Field},
	{"pwd", Member | Field},
	{"passphrase", Member | Field},
	{"secret", Member | Field},
	{"community", Member | Field},
	{"token", Member | Field | HeaderName},
	{"credential", Member},
	{"authorization", Member},
	{"psk", Member},
	{"key", Field},
	{"auth", HeaderName},
	{"cookie", HeaderName},
	{"session", HeaderName},
}

// Named says whether name, case aside, reads as a credential's to r: it holds one of r's words, or is pass, which other
// words hold, where r reads no header.
func Named(r Reader, name string) bool {
	n := strings.ToLower(name)
	if n == "pass" && r != HeaderName {
		return true
	}
	for _, w := range words {
		if w.by&r != 0 && strings.Contains(n, w.word) {
			return true
		}
	}
	return false
}
