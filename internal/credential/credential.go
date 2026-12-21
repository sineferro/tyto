// SPDX-License-Identifier: BSD-3-Clause

package credential

import (
	"slices"
	"strconv"
	"strings"
)

// Headers are the names of the headers whose whole value is a credential.
var Headers = []string{"X-Auth-Token", "Authorization", "Set-Cookie", "Cookie", "Proxy-Authorization", "X-CSRF-Token",
	"X-XSRF-Token", "X-Api-Key", "Api-Key", "X-Auth-Key"}

// Challenges are the names of the headers that carry authentication challenges, whose parameters may be bound to a
// session or a realm.
var Challenges = []string{"WWW-Authenticate", "Proxy-Authenticate", "Authentication-Info", "Proxy-Authentication-Info"}

// Logged are the names a log line may never carry the value of: every credential and challenge header, and the
// password a command takes. A log redacts these by key at any depth, as a trace redacts the headers.
var Logged = slices.Concat(Headers, Challenges, []string{"password"})

// Header says whether a header, by its name in any case, carries a credential: one of Headers, or of extra.
func Header(name string, extra []string) bool {
	match := func(h string) bool { return strings.EqualFold(h, name) }
	return slices.ContainsFunc(Headers, match) || slices.ContainsFunc(extra, match)
}

// Challenge says whether a header, by its name in any case, carries authentication challenges.
func Challenge(name string) bool {
	return slices.ContainsFunc(Challenges, func(h string) bool { return strings.EqualFold(h, name) })
}

// Secrets are the credentials a header's value holds, which may echo elsewhere: a token, the token after an
// authorization scheme, a cookie's own value, a challenge's nonce, opaque and token68. A cookie's attributes and a
// challenge's other parameters, such as its realm, are no credential, and a value already redacted holds none.
func Secrets(name, v string, extra []string) []string {
	switch {
	case Marked(v) || v == "":
		return nil
	case Challenge(name):
		_, _, s := RedactChallengeOf(name, v)
		return s
	case strings.EqualFold(name, "Set-Cookie"):
		first, _, _ := strings.Cut(v, ";")
		return cookieValue(nil, first)
	case strings.EqualFold(name, "Cookie"):
		var out []string
		for pair := range strings.SplitSeq(v, ";") {
			out = cookieValue(out, pair)
		}
		return out
	case strings.EqualFold(name, "Authorization") || strings.EqualFold(name, "Proxy-Authorization"):
		if _, after, ok := strings.Cut(v, " "); ok && strings.TrimSpace(after) != "" {
			return []string{strings.TrimSpace(after)}
		}
		return []string{v}
	case Header(name, extra):
		return []string{v}
	}
	return nil
}

func cookieValue(out []string, pair string) []string {
	pair = strings.TrimSpace(pair)
	if _, value, ok := strings.Cut(pair, "="); ok {
		pair = value
	}
	if pair = strings.Trim(pair, `"`); pair != "" {
		out = append(out, pair)
	}
	return out
}

// Redaction is how a redacted value is written: "<redacted:N>", N its length in bytes. Marked reads it back.
func Redaction(n int) string { return "<redacted:" + strconv.Itoa(n) + ">" }

const markerPrefix = "<redacted:"

// maxMarker is the longest redaction: the prefix, the digits of the largest int and the closing bracket.
const maxMarker = len(markerPrefix) + 19 + 1

// Marked says whether a value is exactly one redaction: "<redacted:", a length in decimal digits as Redaction
// writes it, with no leading zero, and ">".
func Marked(v string) bool {
	n, ok := strings.CutPrefix(v, markerPrefix)
	if n, ok2 := strings.CutSuffix(n, ">"); ok && ok2 && n != "" && strings.Trim(n, "0123456789") == "" &&
		(n == "0" || n[0] != '0') {
		_, err := strconv.Atoi(n)
		return err == nil
	}
	return false
}

// Redacted is the length the redaction v stands for, where v is exactly one, as Marked says.
func Redacted(v string) (int, bool) {
	if !Marked(v) {
		return 0, false
	}
	n, _ := strconv.Atoi(v[len(markerPrefix) : len(v)-1])
	return n, true
}

// Holds says whether v holds a redaction anywhere in it.
func Holds(v string) bool {
	for {
		i := strings.Index(v, markerPrefix)
		if i < 0 {
			return false
		}
		if MarkedAt(v[i:]) > 0 {
			return true
		}
		v = v[i+1:]
	}
}

// at is the byte of v at i, which the challenge reader reads only through it.
func at(v string, i int) byte {
	step(1)
	return v[i]
}

// MarkedAt is the length of the redaction v starts with, or 0; it reads no more than the longest one.
func MarkedAt(v string) int {
	if v == "" || v[0] != '<' {
		return 0
	}
	step(min(len(v), maxMarker))
	if end := strings.IndexByte(v[:min(len(v), maxMarker)], '>'); end > 0 && Marked(v[:end+1]) {
		return end + 1
	}
	return 0
}

func tchar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// secretParams are the challenge parameters whose values are bound to a session.
var secretParams = []string{"nonce", "opaque", "nextnonce", "rspauth"}

// RedactChallenge is a challenge header's value with each parameter's value and each token68 redacted in place,
// the schemes and parameter names kept, and each value redacted by its unquoted length; past what it cannot read,
// all is redacted. A word is a scheme only at the start of the value or straight after a comma, and a scheme or a
// name only where a blank, a comma, an equals sign or the end follows it; any other word that is no parameter is a
// secret, so is redacted. It says how many values it redacted and which of them are credentials. A redaction
// already there stays as it is.
func RedactChallenge(v string) (string, int, []string) { return redactChallenge(v, true) }

// RedactChallengeOf is RedactChallenge for the challenge header name: the info headers answer a challenge, so hold
// no scheme, and every word in them that is no parameter is a secret.
func RedactChallengeOf(name, v string) (string, int, []string) {
	info := strings.EqualFold(name, "Authentication-Info") || strings.EqualFold(name, "Proxy-Authentication-Info")
	return redactChallenge(v, !info)
}

func redactChallenge(v string, schemes bool) (string, int, []string) {
	var b strings.Builder
	var secrets []string
	n := 0
	redact := func(value string, secret bool) {
		if Marked(value) {
			b.WriteString(value)
			return
		}
		b.WriteString(Redaction(len(value)))
		n++
		if secret {
			secrets = append(secrets, value)
		}
	}
	space := func(c byte) bool { return c == ' ' || c == '\t' }
	scheme := schemes
	for i := 0; i < len(v); {
		if c := at(v, i); space(c) || c == ',' {
			if c == ',' {
				scheme = schemes
			}
			b.WriteByte(c)
			i++
			continue
		}
		if m := MarkedAt(v[i:]); m > 0 {
			b.WriteString(v[i : i+m])
			i, scheme = i+m, false
			continue
		}
		j := i
		for j < len(v) && tchar(at(v, j)) {
			j++
		}
		if j == i {
			redact(v[i:], false)
			break
		}
		k := j
		for k < len(v) && space(at(v, k)) {
			k++
		}
		param := k < len(v) && at(v, k) == '='
		if param {
			m := k + 1
			for m < len(v) && space(at(v, m)) {
				m++
			}
			param = m < len(v) && (tchar(at(v, m)) || at(v, m) == '"' || MarkedAt(v[m:]) > 0)
		}
		// A word is a scheme or a name only where it plainly ends: what runs on into it is a secret, as is a word
		// whose equals sign starts no value, such as token68's padding.
		ends := j == len(v) || space(at(v, j)) || at(v, j) == ',' || at(v, j) == '=' && param
		switch {
		case param:
		case scheme && ends:
			b.WriteString(v[i:j])
			i, scheme = j, false
			continue
		default:
			e := i
			for e < len(v) && !space(at(v, e)) && at(v, e) != ',' {
				e++
			}
			redact(v[i:e], true)
			i, scheme = e, false
			continue
		}
		// A parameter: its name, the equals sign, then a quoted string or a token.
		secret := slices.ContainsFunc(secretParams, func(p string) bool { return strings.EqualFold(p, v[i:j]) })
		b.WriteString(v[i : k+1])
		i = k + 1
		for i < len(v) && (at(v, i) == ' ' || at(v, i) == '\t') {
			b.WriteByte(at(v, i))
			i++
		}
		if i < len(v) && at(v, i) == '"' {
			var inner strings.Builder
			end := i + 1
			for ; end < len(v) && at(v, end) != '"'; end++ {
				if at(v, end) == '\\' && end+1 < len(v) {
					end++
				}
				inner.WriteByte(at(v, end))
			}
			b.WriteByte('"')
			redact(inner.String(), secret)
			if end < len(v) {
				b.WriteByte('"')
			}
			i = min(end+1, len(v))
		} else {
			end := i
			for end < len(v) && at(v, end) != ',' && at(v, end) != ' ' && at(v, end) != '\t' {
				end++
			}
			if end > i {
				redact(v[i:end], secret)
			}
			i = end
		}
		scheme = false
	}
	return b.String(), n, secrets
}
