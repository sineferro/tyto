// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sineferro/tyto/internal/format/trace"
)

var defaultRules = []*regexp.Regexp{
	regexp.MustCompile(`^[0-9a-fA-F]{8}-([0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}$`),
	regexp.MustCompile(`^[0-9a-fA-F]{2}([:-]?[0-9a-fA-F]{2}){5}$`),
	regexp.MustCompile(`^[0-9]{6,}$`),
	regexp.MustCompile(`^[0-9a-fA-F]{12,}$`),
}

var collections = []string{"Sessions", "Accounts", "Certificates", "Tasks"}

// Templater turns the identifying segments of a path into {idN} tokens, the same value always into the
// same token. It is safe for concurrent use.
type Templater struct {
	rules []*regexp.Regexp

	mu   sync.Mutex
	ids  map[[sha256.Size]byte]int // by hash, so a hostile segment of any length costs the same
	next int
}

// NewTemplater adds rules to the default ones; a rule that does not compile is refused.
func NewTemplater(rules []string) (*Templater, error) {
	t := &Templater{rules: slices.Clone(defaultRules), ids: map[[sha256.Size]byte]int{}}
	for i, r := range rules {
		re, err := regexp.Compile(r)
		if err != nil {
			return nil, fmt.Errorf("record: path rule %d does not compile", i+1)
		}
		t.rules = append(t.rules, re)
	}
	return t, nil
}

// Path is raw, a path without its query, templated. A segment is judged by its percent-decoded form, and one
// that is not valid percent-encoding, or that holds a brace and so could pass as a token, is an identifier.
func (t *Templater) Path(raw string) string {
	segs := strings.Split(raw, "/")
	prev := ""
	for i, seg := range segs {
		v, err := url.PathUnescape(seg)
		if err != nil {
			v = seg
		}
		if seg != "" && (err != nil || strings.ContainsAny(v, "{}") || slices.Contains(collections, prev) || t.matches(v)) {
			segs[i] = t.token(v)
		}
		prev = v
	}
	return strings.Join(segs, "/")
}

func (t *Templater) matches(v string) bool {
	for _, re := range t.rules {
		if re.MatchString(v) {
			return true
		}
	}
	return false
}

func (t *Templater) token(v string) string {
	key := sha256.Sum256([]byte(v))
	t.mu.Lock()
	defer t.mu.Unlock()
	n, ok := t.ids[key]
	if !ok && t.next < MaxTokens {
		t.next++
		n, ok = t.next, true
		t.ids[key] = n
	}
	if !ok {
		return "{id}"
	}
	return "{id" + strconv.Itoa(n) + "}"
}

// QueryParams is a raw query as a line records it: every parameter's name, and the value of the Redfish
// ones, as sent.
func QueryParams(raw string) []trace.Param {
	ps := []trace.Param{}
	for raw != "" && len(ps) < trace.MaxParams {
		var part string
		part, raw, _ = strings.Cut(raw, "&")
		if part == "" {
			continue
		}
		name, value, has := strings.Cut(part, "=")
		p := trace.Param{Name: trace.Text(name)}
		if has && trace.RedfishParam(name) {
			v := trace.Text(value)
			p.Value = &v
		}
		ps = append(ps, p)
	}
	return ps
}

// afterAuthority splits an http or https URL, or a scheme-relative one, as a browser reads it into the form
// it is rewritten in and what follows its authority; ok is false for any other value. A browser drops tabs,
// takes a backslash for a slash, skips any run of either after the scheme, and reads an http URL with no
// slashes as absolute against the run's https.
func afterAuthority(value string) (lead, rest string, ok bool) {
	v := strings.ReplaceAll(value, "\t", "")
	var after string
	if scheme, tail, found := strings.Cut(v, ":"); found && (strings.EqualFold(scheme, "http") ||
		strings.EqualFold(scheme, "https")) {
		after = strings.TrimLeft(tail, `/\`)
		if after == tail && strings.EqualFold(scheme, "https") {
			return "", "", false
		}
		lead = "https://"
	} else {
		after = strings.TrimLeft(v, `/\`)
		if len(v)-len(after) < 2 {
			return "", "", false
		}
		lead = "//"
	}
	if end := strings.IndexAny(after, `/\?#`); end >= 0 {
		rest = after[end:]
	}
	return lead, rest, true
}

// NamesAuthority says whether a Location value names an authority, so that the run rewrites it to its own.
func NamesAuthority(value string) bool {
	_, _, ok := afterAuthority(value)
	return ok
}

// rewriteLocation points a Location value that names an authority at authority, the run's own, and says
// whether it did. Control bytes in what follows the authority are percent-encoded, and a backslash that ends
// it is the slash a browser reads it as, so no part of the old authority can be read as the new one's.
func rewriteLocation(value, authority string) (string, bool) {
	lead, rest, ok := afterAuthority(value)
	if !ok {
		return value, false
	}
	var b strings.Builder
	b.WriteString(lead + authority)
	for i := range len(rest) {
		switch c := rest[i]; {
		case i == 0 && c == '\\':
			b.WriteByte('/')
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, "%%%02X", c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), true
}
