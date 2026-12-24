// SPDX-License-Identifier: BSD-3-Clause

package capdir

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/credential"
)

// isEscaped reports whether v is a header value written as capture records one that is not valid
// UTF-8: each invalid byte as \xNN, a backslash as \\, and at least one invalid byte.
func isEscaped(v string) bool {
	raw, ok := UnescapeNonUTF8(v)
	return ok && !utf8.ValidString(raw) && escape(raw) == v
}

// UnescapeNonUTF8 is the bytes a header value or reason EscapeNonUTF8 wrote stands for, and whether v reads as one.
func UnescapeNonUTF8(v string) (string, bool) {
	var raw []byte
	for i := 0; i < len(v); i++ {
		switch {
		case v[i] != '\\':
			raw = append(raw, v[i])
		case strings.HasPrefix(v[i:], `\\`):
			raw = append(raw, '\\')
			i++
		case strings.HasPrefix(v[i:], `\x`) && i+4 <= len(v):
			n, err := strconv.ParseUint(v[i+2:i+4], 16, 8)
			if err != nil {
				return "", false
			}
			raw = append(raw, byte(n))
			i += 3
		default:
			return "", false
		}
	}
	return string(raw), true
}

// EscapeNonUTF8 is a header value or reason as requests.jsonl holds it: v as it is when it is valid UTF-8,
// else each invalid byte as \xNN and each backslash doubled, with true, so the caller lists a header's
// index in RawHeaders, or sets RawReason.
func EscapeNonUTF8(v string) (string, bool) {
	if utf8.ValidString(v) {
		return v, false
	}
	return escape(v), true
}

// RedactionLen is the length of the redaction a header value is exactly, as a capture holds one.
func RedactionLen(v string) (int, bool) { return credential.Redacted(v) }

func escape(v string) string {
	var b strings.Builder
	for len(v) > 0 {
		r, n := utf8.DecodeRuneInString(v)
		switch {
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&b, `\x%02x`, v[0])
		case r == '\\':
			b.WriteString(`\\`)
		default:
			b.WriteString(v[:n])
		}
		v = v[n:]
	}
	return b.String()
}
